package kubernetes_test

import (
	"bytes"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/kubernetes"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/fakecluster"
)

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

// A waiver covers what could not be shown. What an attempt reached refuses the
// workload all the same, unless it is accepted with an option of its own, and
// then a warning says so.
func TestWaiverDoesNotCoverWhatWasReached(t *testing.T) {
	t.Parallel()
	for g, change := range map[isolation.Guarantee]func(*fakecluster.Cluster){
		isolation.NoHost:  func(c *fakecluster.Cluster) { c.HostOpen = true },
		isolation.NoVsock: func(c *fakecluster.Cluster) { c.Vsock = true },
	} {
		waived := launch("a")
		waived.Profile.Waive[g] = "the test waives it"
		t.Run(string(g), func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.c.Do(change)
			_, err := e.platform.Prepare(t.Context(), waived)
			refusal, ok := errors.AsType[*isolation.RefusedError](err)
			if !ok {
				t.Fatalf("Prepare = %v", err)
			}
			for _, p := range refusal.Problems {
				if p.Guarantee == g && (!strings.Contains(p.Reason, "does not hold: ") || !strings.Contains(p.Remedy, "WithAcceptReached")) {
					t.Errorf("problem %+v", p)
				}
			}
			if !strings.Contains(err.Error(), string(g)) {
				t.Errorf("the refusal does not name %s: %v", g, err)
			}
			if e.c.Started(e.name(waived)) {
				t.Error("the workload ran")
			}
		})
		t.Run(string(g)+" accepted", func(t *testing.T) {
			t.Parallel()
			var out lockedBuffer
			e := newEnv(t, kubernetes.WithAcceptReached(g), kubernetes.WithLogger(slog.New(slog.NewTextHandler(&out, nil))))
			e.c.Do(change)
			in := e.running(t, waived)
			f := finding(t, in.Report(), g)
			if f.Level != isolation.Missing || !strings.Contains(f.Detail, "a") {
				t.Errorf("%s = %s (%s)", g, f.Level, f.Detail)
			}
			if !strings.Contains(out.String(), "level=WARN msg=\"kubernetes: an accepted attempt reached") {
				t.Errorf("no warning: %s", out.String())
			}
		})
		t.Run(string(g)+" accepted without a waiver", func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, kubernetes.WithAcceptReached(g))
			e.c.Do(change)
			l := launch("a")
			delete(l.Profile.Waive, g)
			if _, err := e.platform.Prepare(t.Context(), l); !errors.Is(err, isolation.ErrRefused) {
				t.Errorf("Prepare = %v", err)
			}
		})
	}
}

func TestAcceptReachedNamesAGuarantee(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	if _, err := hostControl(t, e, kubernetes.WithAcceptReached("network.everything")); !errors.Is(err, kubernetes.ErrInvalidOption) {
		t.Errorf("New = %v", err)
	}
}
