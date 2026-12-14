package webapitest_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/auth/webapi/webapitest"
)

func TestMemoryStore(t *testing.T) {
	t.Parallel()
	webapitest.Run(t, func(*testing.T) webapitest.Seeder { return &webapitest.MemoryStore{} })
}

func TestMemoryStoreIdentities(t *testing.T) {
	t.Parallel()
	webapitest.RunIdentities(t, func(*testing.T) webapitest.IdentitySeeder { return &webapitest.MemoryStore{} })
}
