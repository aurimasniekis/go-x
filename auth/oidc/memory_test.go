package oidc_test

import (
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/oidc/oidctest"
)

var time0 = time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)

func TestMemoryStoreConformance(t *testing.T) {
	t.Parallel()
	oidctest.RunStateStore(t, func(*testing.T) oidc.StateStore { return oidc.NewMemoryStore() })
}
