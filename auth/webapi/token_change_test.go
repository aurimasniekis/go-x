package webapi_test

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/auth/webapi"
)

// checkedTokens is a token store that calls the [webapi.ChangeCheck] of a
// write before it makes it.
type checkedTokens struct {
	token.Store[webapi.TokenScope]
	re *raceEnv

	mu sync.Mutex
	// inWrite runs inside the next write that carries a check, before the check.
	inWrite func()
	// checked says, for each write made since the last call of writes, whether
	// it carried a check.
	checked []string
}

func newCheckedTokens(t *testing.T) (*raceEnv, *checkedTokens) {
	t.Helper()
	re := newRaceEnv(t)
	s := &checkedTokens{Store: re.ts.Store, re: re}
	re.ts.Store = s
	return re, s
}

func (s *checkedTokens) next(hook func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.inWrite = hook
}

func (s *checkedTokens) writes() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := s.checked
	s.checked = nil
	return out
}

func (s *checkedTokens) check(ctx context.Context, write, ownerID string) error {
	check, ok := webapi.ChangeCheckFrom(ctx)
	s.mu.Lock()
	if ok {
		write += " checked"
	}
	s.checked = append(s.checked, write)
	var hook func()
	if ok {
		hook, s.inWrite = s.inWrite, nil
	}
	s.mu.Unlock()
	if !ok {
		return nil
	}
	if hook != nil {
		hook()
	}
	now, err := s.re.store.UserByID(ctx, ownerID)
	if err != nil && !errors.Is(err, webapi.ErrNotFound) {
		return err
	}
	return check(ctx, nil, now)
}

func (s *checkedTokens) Insert(ctx context.Context, r token.Record[webapi.TokenScope], digest []byte) error {
	if err := s.check(ctx, "insert", r.OwnerID); err != nil {
		return err
	}
	return s.Store.Insert(ctx, r, digest)
}

func (s *checkedTokens) Revoke(ctx context.Context, id string, at time.Time) error {
	r, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	if err := s.check(ctx, "revoke", r.OwnerID); err != nil {
		return err
	}
	return s.Store.Revoke(ctx, id, at)
}

func (re *raceEnv) tokensOf(id string) []token.Record[webapi.TokenScope] {
	re.t.Helper()
	recs, err := re.tokens.List(context.Background(), token.Filter{OwnerID: id, IncludeRevoked: true})
	if err != nil {
		re.t.Fatal(err)
	}
	return recs
}

func (re *raceEnv) successes(action string) int {
	n := 0
	events := re.sink.Events()
	for i := range events {
		if events[i].Action == action && events[i].Outcome == "success" {
			n++
		}
	}
	return n
}

func TestTokenWritesRunTheChangeCheck(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		// meanwhile runs inside the write, before its check.
		meanwhile func(re *raceEnv, c *client, id string)
		status    int
		code      string
	}{
		{"session ended", func(re *raceEnv, c *client, _ string) {
			if err := re.sessions.Revoke(context.Background(), c.cookieValue("session"), "admin"); err != nil {
				re.t.Error(err)
			}
		}, http.StatusUnauthorized, "unauthenticated"},
		{"account disabled", func(re *raceEnv, _ *client, id string) { re.store.disable(id) }, http.StatusUnauthorized, "unauthenticated"},
		{"check fails", func(re *raceEnv, _ *client, _ string) {
			re.ss.mu.Lock()
			defer re.ss.mu.Unlock()
			re.ss.failLookup = errors.New("db down")
		}, http.StatusInternalServerError, "internal_error"},
	}
	for _, tc := range cases {
		t.Run("issue, "+tc.name, func(t *testing.T) {
			t.Parallel()
			re, s := newCheckedTokens(t)
			u := re.addUser("alice", "member")
			c := re.newClient()
			c.login(u.Username)
			s.next(func() { tc.meanwhile(re, c, u.ID) })

			c.wantStatus(c.post("/auth/tokens", map[string]any{"name": "ci"}), tc.status, tc.code)

			if recs := re.tokensOf(u.ID); len(recs) != 0 {
				t.Errorf("stored %d tokens", len(recs))
			}
			if n := re.successes("token.issue"); n != 0 {
				t.Errorf("%d successes audited", n)
			}
			if tc.status == http.StatusUnauthorized {
				re.wantRefusal("token.issue")
			}
		})
		t.Run("revoke, "+tc.name, func(t *testing.T) {
			t.Parallel()
			re, s := newCheckedTokens(t)
			u := re.addUser("alice", "member")
			c := re.newClient()
			c.login(u.Username)
			tid := c.post("/auth/tokens", map[string]any{"name": "ci"}).str("id")
			s.next(func() { tc.meanwhile(re, c, u.ID) })

			c.wantStatus(c.delete("/auth/tokens/"+tid), tc.status, tc.code)

			if recs := re.tokensOf(u.ID); len(recs) != 1 || !recs[0].Active(re.now()) {
				t.Errorf("tokens: %+v, want the one still active", recs)
			}
			if n := re.successes("token.revoke"); n != 0 {
				t.Errorf("%d successes audited", n)
			}
			if tc.status == http.StatusUnauthorized {
				re.wantRefusal("token.revoke")
			}
		})
	}
}

// The revocation of a token the API refuses after storing it carries no check:
// a store would refuse it for the session that has ended.
func TestRefusedTokenIsRevokedWithoutACheck(t *testing.T) {
	t.Parallel()
	re, s := newCheckedTokens(t)
	u := re.addUser("alice", "member")
	c := re.newClient()
	c.login(u.Username)
	re.ts.afterInsert.set(func() { re.endSessions(u.ID) })

	c.wantStatus(c.post("/auth/tokens", map[string]any{"name": "ci"}), http.StatusUnauthorized, "unauthenticated")

	if got, want := s.writes(), []string{"insert checked", "revoke"}; !slices.Equal(got, want) {
		t.Errorf("writes: %q, want %q", got, want)
	}
	if recs := re.tokensOf(u.ID); len(recs) != 1 || recs[0].Active(re.now()) {
		t.Errorf("tokens: %+v, want one revoked", recs)
	}
	re.wantRefusal("token.issue")
}
