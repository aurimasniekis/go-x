package webapi_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/webapi"
)

// failingRevokeStore is a session store whose Revoke returns the error set
// with fail. before runs at the start of every Revoke.
type failingRevokeStore struct {
	*session.MemoryStore
	err    atomic.Pointer[error]
	before func()
}

func (s *failingRevokeStore) fail(err error) { s.err.Store(&err) }

func (s *failingRevokeStore) Revoke(ctx context.Context, digest []byte, reason string, at time.Time) error {
	if s.before != nil {
		s.before()
	}
	if err := s.err.Load(); err != nil && *err != nil {
		return *err
	}
	return s.MemoryStore.Revoke(ctx, digest, reason, at)
}

func newRevokeEnv(t *testing.T) (*env, *failingRevokeStore, *faulty) {
	t.Helper()
	store := &failingRevokeStore{MemoryStore: session.NewMemoryStore()}
	users := &faulty{}
	e := newEnv(t, func(e *env, _ *[]webapi.Option) {
		var err error
		if e.sessions, err = session.NewManager(store, session.WithClock(e.now)); err != nil {
			t.Fatal(err)
		}
		e.wrapUsers = func(u webapi.UserStore) webapi.UserStore { users.UserStore = u; return users }
	})
	return e, store, users
}

// logouts returns the recorded logout events as "outcome:reason".
func (e *env) logouts() []string {
	var out []string
	evs := e.sink.Events()
	for i := range evs {
		if evs[i].Action == "logout" {
			out = append(out, string(evs[i].Outcome)+":"+evs[i].Reason)
		}
	}
	return out
}

func TestLogoutWhenTheSessionCannotBeEnded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		err    error
		status int
		code   string
	}{
		{"store error", errInjected, http.StatusInternalServerError, "internal_error"},
		{"deadline", fmt.Errorf("store: %w", context.DeadlineExceeded), http.StatusGatewayTimeout, "deadline_exceeded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e, store, _ := newRevokeEnv(t)
			alice := e.addUser("alice", "member")
			c := e.newClient()
			c.login("alice")
			cookie := c.cookieValue("session")
			store.fail(tc.err)

			r := c.postEmpty("/auth/logout")

			c.wantStatus(r, tc.status, tc.code)
			if strings.Contains(string(r.Raw), "injected") {
				t.Errorf("the cause leaked: %s", r.Raw)
			}
			if got := r.Header.Values("Set-Cookie"); len(got) != 0 {
				t.Errorf("Set-Cookie: %q, want none", got)
			}
			if c.cookieValue("session") != cookie {
				t.Error("the browser lost its cookie")
			}
			list, err := e.sessions.List(t.Context(), alice.ID)
			if err != nil {
				t.Fatal(err)
			}
			if len(list) != 1 {
				t.Errorf("live sessions: %d, want 1", len(list))
			}
			want := []string{string(audit.OutcomeFailure) + ":internal_error"}
			if got := e.logouts(); !slices.Equal(got, want) {
				t.Errorf("logout events: %v, want %v", got, want)
			}

			// The same browser can try again.
			store.fail(nil)
			r = c.postEmpty("/auth/logout")
			c.wantStatus(r, http.StatusNoContent, "")
			if c.cookieValue("session") != "" {
				t.Error("cookie survives logout")
			}
			want = append(want, string(audit.OutcomeSuccess)+":")
			if got := e.logouts(); !slices.Equal(got, want) {
				t.Errorf("logout events: %v, want %v", got, want)
			}
		})
	}
}

// A session whose account is gone has no user to name in the audit log.
func TestLogoutFailureWithoutAUser(t *testing.T) {
	t.Parallel()
	e, store, users := newRevokeEnv(t)
	e.addUser("alice", "member")
	c := e.newClient()
	c.login("alice")
	users.set("UserByID", webapi.ErrNotFound)
	store.fail(errInjected)

	r := c.postEmpty("/auth/logout")

	wantInternal(t, r)
	if c.cookieValue("session") == "" {
		t.Error("the browser lost its cookie")
	}
	if got := e.logouts(); len(got) != 0 {
		t.Errorf("logout events: %v, want none", got)
	}
}

func TestLogoutWithNothingToEnd(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		setup func(t *testing.T, e *env, c *client, userID string)
		opts  []reqOpt
	}{
		"no session":     {},
		"unknown cookie": {opts: []reqOpt{withHeader("Cookie", "session=unknown")}},
		"ended session": {setup: func(t *testing.T, e *env, c *client, userID string) {
			t.Helper()
			c.login("alice")
			if _, err := e.sessions.RevokeUser(t.Context(), userID, "", "test"); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e, store, _ := newRevokeEnv(t)
			alice := e.addUser("alice", "member")
			c := e.newClient()
			if tc.setup != nil {
				tc.setup(t, e, c, alice.ID)
			}
			// Such a logout must not depend on the store revoking anything.
			store.fail(errInjected)

			r := c.do(http.MethodPost, "/auth/logout", nil, tc.opts...)

			c.wantStatus(r, http.StatusNoContent, "")
			if got := r.Header.Get("Set-Cookie"); !strings.Contains(got, "Max-Age=0") {
				t.Errorf("Set-Cookie: %q, want a cleared cookie", got)
			}
			if got := e.logouts(); len(got) != 0 {
				t.Errorf("logout events: %v, want none", got)
			}
		})
	}
}

func TestLogoutIsRecordedAfterTheRevocation(t *testing.T) {
	t.Parallel()
	e, store, _ := newRevokeEnv(t)
	e.addUser("alice", "member")
	c := e.newClient()
	c.login("alice")
	var revoked atomic.Bool
	store.before = func() {
		revoked.Store(true)
		if got := e.logouts(); len(got) != 0 {
			t.Errorf("recorded before the revocation: %v", got)
		}
	}

	c.wantStatus(c.postEmpty("/auth/logout"), http.StatusNoContent, "")

	if !revoked.Load() {
		t.Fatal("no session was revoked")
	}
	if got := e.logouts(); len(got) != 1 {
		t.Errorf("logout events: %v, want one", got)
	}
}
