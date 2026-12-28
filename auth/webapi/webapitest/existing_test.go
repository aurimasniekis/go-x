package webapitest_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/auth/webapi/webapitest"
)

func TestMemoryStoreExistingReport(t *testing.T) {
	t.Parallel()
	webapitest.RunExistingReport(t, func(*testing.T) webapitest.Seeder { return &webapitest.MemoryStore{} })
}
