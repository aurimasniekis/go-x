package fsguard_test

import (
	"bufio"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/aurimasniekis/go-x/fsguard"
)

const helperEnv = "FSGUARD_TEST_LOCK"

// TestMain doubles as the lock-holding child process of the contention tests:
// with helperEnv set it takes the lock, reports its PID and holds the lock
// until stdin closes.
func TestMain(m *testing.M) {
	if path := os.Getenv(helperEnv); path != "" {
		l, err := fsguard.AcquireLock(path)
		if err != nil {
			_, _ = fmt.Fprintln(os.Stdout, "error:", err)
			os.Exit(1)
		}
		_, _ = fmt.Fprintln(os.Stdout, "ready", os.Getpid())
		_, _ = bufio.NewReader(os.Stdin).ReadString('\n')
		_ = l.Close()
		os.Exit(0)
	}
	os.Exit(m.Run())
}

func lockPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "LOCK")
}
