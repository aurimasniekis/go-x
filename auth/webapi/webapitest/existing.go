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

func (s *signup) context(ctx context.Context) context.Context {
	ctx = webapi.ContextWithExistingReport(ctx, func() { s.existed.Store(true) })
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
// user.signup. Support is optional: [Run] does not require it. newStore returns
// a new, empty store.
func RunExistingReport(t *testing.T, newStore func(t *testing.T) Seeder) {
	t.Helper()

	t.Run("a linked identity is reported", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
		c := oidc.Claims{Issuer: "https://idp.example", Subject: "sub-1", PreferredUsername: "bob"}
		var first, second signup
		a, err := s.CreateFederated(first.context(t.Context()), c)
		if err != nil {
			t.Fatal(err)
		}
		if first.existed.Load() {
			t.Error("CreateFederated reported an existing user for the account it created")
		}
		b, err := s.CreateFederated(second.context(t.Context()), c)
		if err != nil || b.ID != a.ID {
			t.Fatalf("second CreateFederated: %v, %v, want the linked user %q", b, err, a.ID)
		}
		if !second.existed.Load() {
			t.Error("CreateFederated returned the linked user without webapi.ReportExisting")
		}
		if second.recorded.Load() {
			t.Error("CreateFederated called the ChangeRecord and created nothing")
		}
	})

	t.Run("racing first sign-ins sign up once", func(t *testing.T) {
		t.Parallel()
		s := newStore(t)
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
