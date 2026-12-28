package webapi_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/auth/webapi/webapitest"
)

var errReply = errors.New("reply lost")

// outcomes counts the events of an action by outcome.
func outcomes(e *env, action string) (success, failure int) {
	events := e.sink.Events()
	for i := range events {
		ev := &events[i]
		switch {
		case ev.Action != action:
		case ev.Outcome == audit.OutcomeSuccess:
			success++
		case ev.Outcome == audit.OutcomeFailure:
			failure++
		}
	}
	return success, failure
}

// late is a store whose next identity lookup misses a linked identity, as that
// of a first sign-in does that raced another.
type late struct {
	*webapitest.MemoryStore
	miss atomic.Bool
}

func (s *late) UserByIdentity(ctx context.Context, issuer, subject string) (webapi.User, error) {
	if s.miss.Swap(false) {
		return webapi.User{}, webapi.ErrNotFound
	}
	return s.MemoryStore.UserByIdentity(ctx, issuer, subject)
}

func TestSSORacingFirstSignInsSignUpOnce(t *testing.T) {
	t.Parallel()
	for _, strict := range []bool{false, true} {
		t.Run(map[bool]string{false: "default", true: "strict audit"}[strict], func(t *testing.T) {
			t.Parallel()
			var extra []webapi.Option
			if strict {
				extra = append(extra, webapi.WithStrictAudit())
			}
			store := &late{}
			se := newSSOEnvWith(t, newIDP(t), &oidc.JITRules{}, func(e *env) {
				store.MemoryStore = e.users
				e.wrapUsers = func(webapi.UserStore) webapi.UserStore { return store }
			}, extra...)
			for range 2 {
				// The second finds no identity and gets the first one's account.
				c := se.newClient()
				store.miss.Store(true)
				if r := se.flow(c, "/auth/sso/idp/start"); r.Header.Get("Location") != "/" {
					t.Fatalf("callback: %d %q", r.Status, r.Header.Get("Location"))
				}
			}
			if ok, _ := outcomes(se.env, "user.signup"); ok != 1 {
				t.Errorf("user.signup events: %d, want 1", ok)
			}
		})
	}
}

func TestReportExistingWithoutAsking(t *testing.T) {
	t.Parallel()
	webapi.ReportExisting(t.Context())
	webapi.ReportExisting(webapi.ContextWithExistingReport(t.Context(), nil))
}

// plainSessions is a session store that does not report revocations.
type plainSessions struct{ session.Store }

func TestSessionRevokeIsRecordedWhenItEndsSomething(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		store  func() session.Store
		events int
	}{
		{"reporting store", func() session.Store { return session.NewMemoryStore() }, 1},
		// It cannot tell: recorded each time, as before.
		{"other store", func() session.Store { return plainSessions{session.NewMemoryStore()} }, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, func(e *env, _ *[]webapi.Option) {
				var err error
				if e.sessions, err = session.NewManager(tc.store(), session.WithClock(e.now)); err != nil {
					t.Fatal(err)
				}
			})
			u := e.addUser("alice", "member")
			e.newClient().login("alice")
			c := e.newClient()
			c.login("alice")
			other := otherSession(t, e, c, u.ID)
			c.wantStatus(c.delete("/auth/sessions/"+other), http.StatusNoContent, "")
			c.wantStatus(c.delete("/auth/sessions/"+other), http.StatusNoContent, "")
			if ok, _ := outcomes(e, "session.revoke"); ok != tc.events {
				t.Errorf("session.revoke events: %d, want %d", ok, tc.events)
			}
		})
	}
}

// otherSession returns the ID of a session of userID that is not c's.
func otherSession(t *testing.T, e *env, c *client, userID string) string {
	t.Helper()
	var list []map[string]any
	if err := json.Unmarshal(c.get("/auth/sessions").Raw, &list); err != nil {
		t.Fatal(err)
	}
	for _, v := range list {
		if current, _ := v["current"].(bool); !current {
			id, _ := v["id"].(string)
			return id
		}
	}
	t.Fatalf("no other session of %s", userID)
	return ""
}

// lossy is a user store whose password write fails after, or instead of,
// storing.
type lossy struct {
	webapi.UserStore
	// write is the hash that ends up stored; nil stores nothing.
	write func(fresh string) string
	// read, when set, fails the reads after the write.
	read   error
	broken bool
	// leave is run after the write, as when the client goes.
	leave func()
}

func (s *lossy) ReplacePasswordHash(ctx context.Context, id, old, fresh string) (bool, error) {
	if s.write != nil {
		if _, err := s.UserStore.ReplacePasswordHash(ctx, id, old, s.write(fresh)); err != nil {
			return false, err
		}
	}
	s.broken = true
	if s.leave != nil {
		s.leave()
	}
	return false, errReply
}

func (s *lossy) UserByID(ctx context.Context, id string) (webapi.User, error) {
	if s.broken && s.read != nil {
		return webapi.User{}, s.read
	}
	if err := ctx.Err(); err != nil {
		return webapi.User{}, err
	}
	return s.UserStore.UserByID(ctx, id)
}

func TestPasswordChangeWithALostReply(t *testing.T) {
	t.Parallel()
	stored := func(fresh string) string { return fresh }
	for _, tc := range []struct {
		name             string
		store            lossy
		leave            bool
		status           int
		othersLive       bool
		success, failure int
		// sessions counts the password.change_sessions events that failed.
		strict   bool
		sessions int
	}{
		{name: "stored", store: lossy{write: stored}, status: http.StatusOK, success: 1},
		{name: "stored and the client left", store: lossy{write: stored}, leave: true, status: http.StatusOK, success: 1},
		{name: "not stored", status: http.StatusInternalServerError, othersLive: true},
		{name: "unreadable", store: lossy{write: stored, read: errReply}, status: http.StatusInternalServerError, failure: 1},
		{name: "neither hash", store: lossy{write: func(string) string { return "another" }}, status: http.StatusInternalServerError, failure: 1},
		// The store wrote the event with the hash: the failure is of the
		// sessions.
		{name: "unreadable after a stored event", store: lossy{write: stored, read: errReply}, strict: true, status: http.StatusInternalServerError, success: 1, sessions: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := tc.store
			e := newEnv(t, func(e *env, opts *[]webapi.Option) {
				if tc.strict {
					*opts = append(*opts, webapi.WithStrictAudit())
				}
				e.wrapUsers = func(u webapi.UserStore) webapi.UserStore {
					store.UserStore = u
					return &store
				}
			})
			u := e.addUser("alice", "member")
			other := e.newClient()
			other.login("alice")
			c := e.newClient()
			c.login("alice")
			body := map[string]string{"current_password": goodPassword, "new_password": newPassword}
			var status int
			if tc.leave {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				store.leave = cancel
				status = c.serveJSON(ctx, "/auth/password", body)
			} else {
				status = c.post("/auth/password", body).Status
			}
			if status != tc.status {
				t.Errorf("status %d, want %d", status, tc.status)
			}
			store.broken = false
			want := http.StatusUnauthorized
			if tc.othersLive {
				want = http.StatusOK
			}
			if r := other.get("/auth/sessions"); r.Status != want {
				t.Errorf("other session of %s: %d, want %d", u.ID, r.Status, want)
			}
			// The session that asked stays signed in: rotated on success,
			// left alone otherwise. A client that left never got its new one.
			if !tc.leave {
				if r := c.get("/auth/sessions"); r.Status != http.StatusOK {
					t.Errorf("own session: %d, want 200", r.Status)
				}
			}
			if _, failed := outcomes(e, "password.change_sessions"); failed != tc.sessions {
				t.Errorf("password.change_sessions failures: %d, want %d", failed, tc.sessions)
			}
			ok, failed := outcomes(e, "password.change")
			if ok != tc.success || failed != tc.failure {
				t.Errorf("password.change: %d successes and %d failures, want %d and %d", ok, failed, tc.success, tc.failure)
			}
		})
	}
}

// stalled is a user store whose password write is stored but reports errReply,
// and one of whose reads after it waits for its context.
type stalled struct {
	webapi.UserStore
	// read is which read after the write waits, from 1; 0 is none.
	read    int32
	written atomic.Bool
	reads   atomic.Int32
	// onStall is run when that read starts to wait.
	onStall func()
}

func (s *stalled) ReplacePasswordHash(ctx context.Context, id, old, fresh string) (bool, error) {
	if _, err := s.UserStore.ReplacePasswordHash(ctx, id, old, fresh); err != nil {
		return false, err
	}
	s.written.Store(true)
	return false, errReply
}

func (s *stalled) UserByID(ctx context.Context, id string) (webapi.User, error) {
	if s.written.Load() && s.reads.Add(1) == s.read {
		if s.onStall != nil {
			s.onStall()
		}
		<-ctx.Done()
		return webapi.User{}, ctx.Err()
	}
	return s.UserStore.UserByID(ctx, id)
}

// faultySessions is a session store whose RevokeUser waits for its context, or
// fails once.
type faultySessions struct {
	session.Store
	stall    atomic.Bool
	failOnce atomic.Bool
	// stallRevoke makes Revoke wait too.
	stallRevoke atomic.Bool
}

func (s *faultySessions) Revoke(ctx context.Context, digest []byte, reason string, at time.Time) error {
	if s.stallRevoke.Load() {
		<-ctx.Done()
		return ctx.Err()
	}
	return s.Store.Revoke(ctx, digest, reason, at)
}

func (s *faultySessions) RevokeUser(ctx context.Context, userID, exceptID, reason string, at time.Time) (int64, error) {
	if s.stall.Load() {
		<-ctx.Done()
		return 0, ctx.Err()
	}
	if s.failOnce.Swap(false) {
		return 0, errReply
	}
	return s.Store.RevokeUser(ctx, userID, exceptID, reason, at)
}

// passwordChange is an account with two sessions whose password change goes to
// stores that misbehave.
type passwordChange struct {
	*env
	sessions   *faultySessions
	own, other *client
}

func newPasswordChange(t *testing.T, users func(webapi.UserStore) webapi.UserStore) passwordChange {
	t.Helper()
	p := passwordChange{sessions: &faultySessions{Store: session.NewMemoryStore()}}
	p.env = newEnv(t, func(e *env, _ *[]webapi.Option) {
		var err error
		if e.sessions, err = session.NewManager(p.sessions, session.WithClock(e.now)); err != nil {
			t.Fatal(err)
		}
		e.wrapUsers = users
	})
	p.addUser("alice", "member")
	p.other, p.own = p.newClient(), p.newClient()
	p.other.login("alice")
	p.own.login("alice")
	return p
}

var passwordBody = map[string]string{"current_password": goodPassword, "new_password": newPassword}

// A store that waits on its context must not hold the request for good: the
// reads and writes that run without its cancellation have timeouts.
func TestPasswordChangeWithAStoreThatStalls(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// read is the read after the write that stalls.
		read       int32
		revocation bool
		status     int
		othersLive bool
	}{
		// The read has a timeout of its own: there is time left to end the
		// other sessions.
		{name: "the read back", read: 1, status: http.StatusInternalServerError},
		{name: "the read back and the revocation", read: 1, revocation: true, status: http.StatusInternalServerError, othersLive: true},
		{name: "the revocation of a stored change", revocation: true, status: http.StatusGatewayTimeout, othersLive: true},
		{name: "the check of the new session", read: 2, status: http.StatusGatewayTimeout},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			store := &stalled{read: tc.read}
			p := newPasswordChange(t, func(u webapi.UserStore) webapi.UserStore {
				store.UserStore = u
				return store
			})
			p.sessions.stall.Store(tc.revocation)
			// Also the discarding of the session that the check refuses.
			store.onStall = func() { p.sessions.stallRevoke.Store(tc.read == 2) }
			// The sessions were made on the real clock, not on the bubble's.
			now := time.Now()
			synctest.Test(t, func(t *testing.T) {
				p.advance(time.Until(now))
				if got := p.own.serveJSON(t.Context(), "/auth/password", passwordBody); got != tc.status {
					t.Errorf("status %d, want %d", got, tc.status)
				}
			})
			p.skew.Store(0)
			want := http.StatusUnauthorized
			if tc.othersLive {
				want = http.StatusOK
			}
			if r := p.other.get("/auth/sessions"); r.Status != want {
				t.Errorf("other session: %d, want %d", r.Status, want)
			}
		})
	}
}

// The outcome is unknown and ending the other sessions fails: every session is
// ended instead, as after a change that cannot finish.
func TestPasswordChangeWithAnUnknownOutcomeTriesAgain(t *testing.T) {
	t.Parallel()
	store := &lossy{write: func(fresh string) string { return fresh }, read: errReply}
	p := newPasswordChange(t, func(u webapi.UserStore) webapi.UserStore {
		store.UserStore = u
		return store
	})
	p.sessions.failOnce.Store(true)
	p.own.wantStatus(p.own.post("/auth/password", passwordBody), http.StatusInternalServerError, "internal_error")
	store.broken = false
	for name, c := range map[string]*client{"other": p.other, "own": p.own} {
		if r := c.get("/auth/sessions"); r.Status != http.StatusUnauthorized {
			t.Errorf("%s session: %d, want 401", name, r.Status)
		}
	}
}

// A sink's context error is the request's own when the request is over.
func TestStrictAuditStoredSinkContextErrorOfACanceledRequest(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	leave := func() {}
	s := newStrict(t, strictSetup{via: func(*strict) via {
		return func(ctx context.Context, next func(context.Context) error) error {
			leave()
			// Past the store's own look at the request, so that the event is
			// still written.
			return next(context.WithoutCancel(ctx))
		}
	}})
	s.addUser("alice", "member")
	c := s.newClient()
	c.login("alice")
	s.sink.cause = context.Canceled
	s.sink.breakOn("mfa.enroll_begin")
	leave = cancel
	if got := c.serve(ctx, http.MethodPost, "/auth/2fa/enroll").Code; got != 499 {
		t.Errorf("status %d, want 499", got)
	}
}

// The refusal of a client without an address comes before the rate limit, so
// it must not add to the audit trail.
func TestSSOStartWithoutClientAddressIsNotRecorded(t *testing.T) {
	t.Parallel()
	se := newSSOEnvWith(t, newIDP(t), nil, nil, webapi.WithClientIP(func(*http.Request) netip.Addr { return netip.Addr{} }))
	r := se.newClient().get("/auth/sso/idp/start")
	if !strings.Contains(r.Header.Get("Location"), "sso_error=unavailable") {
		t.Fatalf("%d %q", r.Status, r.Header.Get("Location"))
	}
	if n := len(se.sink.Events()); n != 0 {
		t.Errorf("%d audit events, want none", n)
	}
}

// serveJSON is [client.serve] for a POST with a body.
func (c *client) serveJSON(ctx context.Context, path string, body any) int {
	c.t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		c.t.Fatal(err)
	}
	req := httptest.NewRequestWithContext(ctx, http.MethodPost, c.e.srv.URL+path, bytes.NewReader(b))
	for _, ck := range c.hc.Jar.Cookies(req.URL) {
		req.AddCookie(ck)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", c.e.srv.URL)
	req.Header.Set("X-CSRF-Token", c.csrf)
	rec := httptest.NewRecorder()
	c.e.srv.Config.Handler.ServeHTTP(rec, req)
	return rec.Code
}

// The store wrote the event into the transaction that was committed, and the
// reply was lost: the API records no second one.
func TestStrictAuditPasswordChangeWithALostReply(t *testing.T) {
	t.Parallel()
	s := newStrict(t, strictSetup{via: func(s *strict) via {
		return func(ctx context.Context, next func(context.Context) error) error {
			record, ok := webapi.ChangeRecordFrom(ctx)
			if err := next(webapi.ContextWithChangeRecord(ctx, nil)); err != nil || !ok {
				return err
			}
			tx := &eventTx{}
			if err := record(ctx, tx, webapi.Stored{}); err != nil {
				return err
			}
			// Committed, but AfterCommit never learns it.
			tx.after = tx.after[:len(tx.after)-1]
			tx.commit(ctx, s.sink.inner)
			return errReply
		}
	}})
	s.addUser("alice", "member")
	c := s.newClient()
	c.login("alice")
	r := c.post("/auth/password", map[string]string{"current_password": goodPassword, "new_password": newPassword})
	c.wantStatus(r, http.StatusOK, "")
	if n := s.successes("password.change"); n != 1 {
		t.Errorf("password.change: %d, want 1", n)
	}
	if n := s.successes("password.change_sessions"); n != 1 {
		t.Errorf("password.change_sessions: %d, want 1", n)
	}
}

// A context error of the sink in a write of the store is a failure of the
// server, unless the request is over too.
func TestStrictAuditStoredSinkContextErrors(t *testing.T) {
	t.Parallel()
	for _, cause := range []error{context.DeadlineExceeded, context.Canceled} {
		for _, kind := range []string{"nil querier", "transaction"} {
			t.Run(kind+" "+cause.Error(), func(t *testing.T) {
				t.Parallel()
				s := newStrict(t, strictSetup{via: func(s *strict) via {
					if kind == "transaction" {
						return s.inTx
					}
					return supports
				}})
				s.addUser("alice", "member")
				c := s.newClient()
				c.login("alice")
				s.sink.cause = cause
				s.sink.breakOn("mfa.enroll_begin")
				c.wantStatus(c.postEmpty("/auth/2fa/enroll"), http.StatusInternalServerError, "internal_error")
			})
		}
	}
}

func TestSSOStartFailureIsRecorded(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, query, action string }{
		{"sign-in", "", "login"},
		{"reauthentication", "?reauth=1", "session.reauth"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			idp := newIDP(t)
			se := newSSOEnvWith(t, idp, nil, nil)
			se.addUser("alice", "member")
			c := se.newClient()
			c.login("alice")
			idp.ModifyDiscovery(func(d map[string]any) { delete(d, "authorization_endpoint") })
			r := c.get("/auth/sso/idp/start" + tc.query)
			if !strings.Contains(r.Header.Get("Location"), "sso_error=unavailable") {
				t.Fatalf("%d %q", r.Status, r.Header.Get("Location"))
			}
			if _, failed := outcomes(se.env, tc.action); failed != 1 {
				t.Errorf("%s failures: %d, want 1", tc.action, failed)
			}
		})
	}
}

func TestTokenLifetimeMessage(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addUser("alice", "member")
	c := e.newClient()
	c.login("alice")
	r := c.post("/auth/tokens", map[string]any{"name": "x", "expires_in": int64(400 * 24 * time.Hour / time.Second)})
	c.wantStatus(r, http.StatusUnprocessableEntity, "validation_failed")
	if !strings.Contains(string(r.Raw), "may set narrower limits") || strings.Contains(string(r.Raw), "1 second") {
		t.Errorf("message: %s", r.Raw)
	}
}
