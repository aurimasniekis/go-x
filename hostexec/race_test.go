package hostexec_test

import (
	"sync"
	"testing"
)

// TestConcurrentCommands runs many commands at once on a fresh SSH Host:
// they must all succeed over a single shared connection.
func TestConcurrentCommands(t *testing.T) {
	t.Parallel()
	w := newWorld(t)
	h := w.ssh(t)
	var wg sync.WaitGroup
	errs := make(chan error, 50)
	for range 50 {
		wg.Go(func() {
			out, err := h.Command(w.helper, "exit", "0").Output(t.Context())
			if err == nil && string(out) != "out" {
				t.Errorf("output %q", out)
			}
			errs <- err
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	masters := 0
	for _, e := range w.logged(t, "ssh-events") {
		if e[0] == "master" {
			masters++
		}
	}
	if masters != 1 {
		t.Errorf("started %d masters, want 1", masters)
	}
}
