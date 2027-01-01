package approvaltest_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/approval/core"
	"github.com/aurimasniekis/go-x/approval/core/approvaltest"
)

func TestRun(t *testing.T) {
	t.Parallel()
	approvaltest.Run(t, func(*testing.T) approval.Store { return approval.NewMemoryStore() })
}
