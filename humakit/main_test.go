package humakit_test

import (
	"os"
	"testing"

	"github.com/aurimasniekis/go-x/humakit"
)

// TestMain installs humakit's error shape once: huma's NewError is global.
func TestMain(m *testing.M) {
	humakit.Install()
	os.Exit(m.Run())
}
