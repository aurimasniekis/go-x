package auditbuffer_test

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/auditbuffer"
)

const killEnv = "AUDITBUFFER_KILL_DB"

// TestWriterProcess is the process TestKilledProcess kills: it writes from
// several goroutines and prints each ID after Write returned nil.
func TestWriterProcess(t *testing.T) { //nolint:paralleltest // runs only as a child process
	path := os.Getenv(killEnv)
	if path == "" {
		t.Skip("helper process of TestKilledProcess")
	}
	b := newBuffer(t, openDB(t, path), auditbuffer.To(&destination{}))
	var (
		mu sync.Mutex
		wg sync.WaitGroup
	)
	for w := range 8 {
		wg.Go(func() {
			for i := range 10_000 {
				id := fmt.Sprintf("w%d-%06d", w, i)
				if err := b.Write(t.Context(), event(id)); err != nil {
					t.Error(err)
					return
				}
				mu.Lock()
				_, _ = os.Stdout.WriteString("stored " + id + "\n")
				mu.Unlock()
			}
		})
	}
	wg.Wait()
}

func TestKilledProcess(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "audit.db")
	cmd := exec.CommandContext(t.Context(), os.Args[0], "-test.run=^TestWriterProcess$") //nolint:gosec // the test binary itself
	cmd.Env = append(os.Environ(), killEnv+"="+path)
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var stored []string
	lines := bufio.NewReader(out)
	// Only whole lines count: the last one may be cut by the kill.
	next := func() bool {
		line, err := lines.ReadString('\n')
		if err != nil {
			return false
		}
		if id, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "stored "); ok {
			stored = append(stored, id)
		}
		return true
	}
	for len(stored) < 200 && next() {
	}
	if err := cmd.Process.Kill(); err != nil { // SIGKILL: no deferred code runs
		t.Fatal(err)
	}
	for next() { // writes reported before the kill took effect count too
	}
	_ = cmd.Wait()
	if len(stored) < 200 {
		t.Fatalf("the writer stored only %d events", len(stored))
	}

	dst := &destination{}
	b := newBuffer(t, openDB(t, path), auditbuffer.To(dst))
	run(t, b)
	until(t, nil, func() bool { return status(t, b).Pending == 0 })
	got := dst.storedIDs()
	slices.Sort(got)
	for _, id := range stored {
		if _, ok := slices.BinarySearch(got, id); !ok {
			t.Errorf("event %s was reported stored and is gone", id)
		}
	}
}
