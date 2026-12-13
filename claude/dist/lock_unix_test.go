//go:build unix

package dist_test

import (
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	"github.com/aurimasniekis/go-x/claude/dist"
)

// A version another process holds the lock of (installing or removing it) is skipped by GC.
func TestGCSkipsLockedVersion(t *testing.T) {
	t.Parallel()
	e := newEnv(t, dist.WithKeep(1))
	e.install(t, "2.1.1", "2.1.2")

	f, err := os.OpenFile(filepath.Join(e.dir, ".2.1.1.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close() //nolint:errcheck // test
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	removed, err := e.m.GC(ctxT(t), nil, nil)
	if err != nil || len(removed) != 0 {
		t.Fatalf("removed %v, %v with 2.1.1 locked", removed, err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	removed, err = e.m.GC(ctxT(t), nil, nil)
	if err != nil || !slices.Equal(removed, vs("2.1.1")) {
		t.Fatalf("removed %v, %v after unlock", removed, err)
	}
}

// Ensure waits for a lock another process holds, polling on the manager's clock.
func TestEnsureWaitsForForeignLock(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.add("2.1.1")
	f, err := os.OpenFile(filepath.Join(e.dir, ".2.1.1.lock"), os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close() //nolint:errcheck // test
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		_, err := e.m.Ensure(ctxT(t), "2.1.1")
		done <- err
	}()
	if err := e.clk.AwaitWaiters(ctxT(t), 1); err != nil { // the install is polling the lock
		t.Fatal(err)
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	for {
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
			return
		default:
			e.clk.Advance(50e6) // 50ms: one poll interval
		}
	}
}
