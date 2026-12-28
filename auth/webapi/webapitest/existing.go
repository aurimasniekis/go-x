package webapitest

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/webapi"
)

// signup watches one call of CreateFederated as the API does: whether the store
// reported an existing user, and whether it wrote the event, which in a
// transaction is when it runs what the record asks to run after the commit.
type signup struct{ existed, recorded atomic.Bool }

// reporting is the context of a call without a ChangeRecord.
func (s *signup) reporting(ctx context.Context) context.Context {
	return webapi.ContextWithExistingReport(ctx, func() { s.existed.Store(true) })
}

// context is that of a call with one.
func (s *signup) context(ctx context.Context) context.Context {
	ctx = s.reporting(ctx)
	return webapi.ContextWithChangeRecord(ctx, func(_ context.Context, q session.TxQuerier, _ webapi.Stored) error {
		if q == nil {
			s.recorded.Store(true)
			return nil
		}
		q.AfterCommit(func() { s.recorded.Store(true) })
		return nil
	})
}

// events is how many user.signup events the API has for the call: the one the
// store wrote, or the one the API records for a call that reported nothing.
func (s *signup) events() int {
	if s.recorded.Load() || !s.existed.Load() {
		return 1
	}
	return 0
}

// RunExistingReport checks that a [webapi.UserStore] calls
// [webapi.ReportExisting] when CreateFederated returns a user it did not
// create, so that racing first SSO sign-ins give one account and one
// user.signup, with a [webapi.ChangeRecord] and without one. Support is
// optional: [Run] does not require it. newStore returns a new, empty store.
func RunExistingReport(t *testing.T, newStore func(t *testing.T) Seeder) {
	t.Helper()

	// A store may refuse to create the first account of all.
	seed := func(t *testing.T) Seeder {
		t.Helper()
		s := newStore(t)
		s.Add(webapi.User{ID: "u1", Username: "alice", PasswordHash: "hash-1"})
		return s
	}

	linked := func(t *testing.T, contextOf func(*signup, context.Context) context.Context) (second *signup) {
		t.Helper()
		s := seed(t)
		c := oidc.Claims{Issuer: "https://idp.example", Subject: "sub-1", PreferredUsername: "bob"}
		first := &signup{}
		second = &signup{}
		a, err := s.CreateFederated(contextOf(first, t.Context()), c)
		if err != nil {
			t.Fatal(err)
		}
		if first.existed.Load() {
			t.Error("CreateFederated reported an existing user for the account it created")
		}
		b, err := s.CreateFederated(contextOf(second, t.Context()), c)
		if err != nil || b.ID != a.ID {
			t.Fatalf("second CreateFederated: %v, %v, want the linked user %q", b, err, a.ID)
		}
		if !second.existed.Load() {
			t.Error("CreateFederated returned the linked user without webapi.ReportExisting")
		}
		return second
	}

	t.Run("a linked identity is reported", func(t *testing.T) {
		t.Parallel()
		if linked(t, (*signup).context).recorded.Load() {
			t.Error("CreateFederated called the ChangeRecord and created nothing")
		}
	})

	// The default of the API: no WithStrictAudit.
	t.Run("a linked identity is reported without a ChangeRecord", func(t *testing.T) {
		t.Parallel()
		linked(t, (*signup).reporting)
	})

	t.Run("racing first sign-ins sign up once", func(t *testing.T) {
		t.Parallel()
		s := seed(t)
		c := oidc.Claims{Issuer: "https://idp.example", Subject: "sub-2", PreferredUsername: "carol"}
		calls := make([]signup, 8)
		ids := make([]string, len(calls))
		var wg sync.WaitGroup
		for i := range calls {
			wg.Go(func() {
				u, err := s.CreateFederated(calls[i].context(t.Context()), c)
				if err != nil {
					t.Errorf("CreateFederated: %v", err)
				}
				ids[i] = u.ID
			})
		}
		wg.Wait()
		events := 0
		for i := range calls {
			events += calls[i].events()
			if ids[i] != ids[0] {
				t.Errorf("racing first sign-ins gave the users %q and %q", ids[0], ids[i])
			}
		}
		if events != 1 {
			t.Errorf("racing first sign-ins give %d user.signup events, want 1", events)
		}
	})
}
