package headless_test

import (
	"os"
	"testing"

	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"
)

// TestMain doubles as the fake claude: headlesstest.Main runs a script
// and exits when the test binary was started as one.
func TestMain(m *testing.M) {
	headlesstest.Main()
	os.Exit(m.Run())
}
