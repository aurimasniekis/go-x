package webapitest_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/auth/webapi/webapitest"
)

func TestMemoryStoreExistingReport(t *testing.T) {
	t.Parallel()
	webapitest.RunExistingReport(t, func(*testing.T) webapitest.Seeder { return &webapitest.MemoryStore{} })
}

// seededOnly refuses to create the first account of all, as a store may.
type seededOnly struct {
	*webapitest.MemoryStore
	added atomic.Bool
}

func (s *seededOnly) Add(u webapi.User) {
	s.added.Store(true)
	s.MemoryStore.Add(u)
}

func (s *seededOnly) CreateFederated(ctx context.Context, c oidc.Claims) (webapi.User, error) {
	if !s.added.Load() {
		return webapi.User{}, errors.New("no account yet")
	}
	return s.MemoryStore.CreateFederated(ctx, c)
}

func TestExistingReportOfAStoreThatNeedsAnAccount(t *testing.T) {
	t.Parallel()
	webapitest.RunExistingReport(t, func(*testing.T) webapitest.Seeder {
		return &seededOnly{MemoryStore: &webapitest.MemoryStore{}}
	})
}
