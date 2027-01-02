package kubernetes_test

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/kubernetes"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/fakecluster"
)

// unconfirmed fails unless Wait says that nothing shows the workload stopped.
func unconfirmed(t *testing.T, in isolation.Instance) {
	t.Helper()
	code, err := waitFor(t, in)
	if !errors.Is(err, isolation.ErrBroken) || !errors.Is(err, isolation.ErrStopUnconfirmed) || code != -1 {
		t.Errorf("Wait = %d, %v; want an unconfirmed stop", code, err)
	}
}

// A Start that fails after the gate was let go, and whose cleanup fails too,
// does not leave a workload running: Broken is closed and the Pod goes once
// the API server answers.
func TestFailedStartWithFailedCleanup(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	in := e.prepare(t, launch("a"))
	pod := e.pod(t)
	instance := fakecluster.Labels(e.c.Get(pod), "metadata", "labels")["go-x-workload/instance"]
	var over atomic.Bool
	e.c.Do(func(c *fakecluster.Cluster) {
		c.Deny = func(m, path string) (int, string) {
			if !over.Load() && strings.HasSuffix(path, pod) &&
				(m == http.MethodDelete || m == http.MethodGet && e.c.Started(instance)) {
				return http.StatusServiceUnavailable, "ServiceUnavailable"
			}
			return 0, ""
		}
	})
	if err := in.Start(t.Context()); err == nil {
		t.Fatal("Start passed")
	}
	broken(t, in)
	over.Store(true)
	gone(t, e.c, pod, 30*time.Second)
}

// The Pod garbage collector writes the phase "Failed" for a node that is gone,
// without a kubelet having stopped anything.
func TestFailedPhaseIsNoProof(t *testing.T) {
	t.Parallel()
	for name, state := range map[string]fakecluster.Object{
		"the container is shown running": nil,
		"the container is shown waiting": {"waiting": fakecluster.Object{"reason": "ContainerCreating"}},
	} {
		for _, reason := range []string{"", "Evicted"} {
			t.Run(name+" "+reason, func(t *testing.T) {
				t.Parallel()
				e := newEnv(t, kubernetes.WithCallTimeout(time.Second))
				in := e.running(t, launch("a"))
				pod := e.pod(t)
				e.c.Change(pod, func(o fakecluster.Object) {
					status := fakecluster.Map(o, "status")
					status["phase"], status["reason"] = "Failed", reason
					if state != nil {
						status["containerStatuses"] = []any{fakecluster.Object{"name": "workload", "state": state}}
					}
				})
				broken(t, in)
				unconfirmed(t, in)
			})
		}
	}
}

// fail writes the phase "Failed" as the Pod garbage collector does, with the
// workload's container still shown running.
func fail(e *env, pod string) {
	e.c.Change(pod, func(o fakecluster.Object) {
		status := fakecluster.Map(o, "status")
		status["phase"] = "Failed"
		status["conditions"] = []any{fakecluster.Object{"type": "DisruptionTarget", "status": "True", "reason": "DeletionByPodGC"}}
	})
}

// The API server removes an ended Pod at once, so the platform's own deletion
// of one shows nothing: not in Close, and not when the phase is written between
// the read of the Pod and its deletion.
func TestDeletingAnEndedPodIsNoProof(t *testing.T) {
	t.Parallel()
	for name, between := range map[string]bool{"read as ended": false, "ended before the deletion": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// The checks are held off, so that it is Close that meets the Pod.
			e := newEnv(t, kubernetes.WithCheckInterval(time.Hour), kubernetes.WithLostAfter(3*time.Hour))
			deny := func(m, path string) (int, string) {
				if m == "WATCH" && strings.HasSuffix(path, "/work/pods") {
					return http.StatusForbidden, "Forbidden"
				}
				return 0, ""
			}
			e.c.Do(func(c *fakecluster.Cluster) { c.Deny = deny })
			in := e.running(t, launch("a"))
			pod := e.pod(t)
			if between {
				e.c.Do(func(c *fakecluster.Cluster) {
					c.Deny = func(m, path string) (int, string) {
						if m == http.MethodDelete && strings.HasSuffix(path, pod) {
							fail(e, pod)
						}
						return deny(m, path)
					}
				})
			} else {
				fail(e, pod)
			}
			if err := in.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
			broken(t, in)
			unconfirmed(t, in)
		})
	}
}

// Not every conflict of a deletion says that the Pod is another one.
func TestConflictIsNoProof(t *testing.T) {
	t.Parallel()
	e := newEnv(t, kubernetes.WithCallTimeout(time.Second))
	in := e.running(t, launch("a"))
	pod := e.pod(t)
	var deletes atomic.Int32
	// The first deletion is taken and the Pod stays; the later ones conflict.
	e.c.Do(func(c *fakecluster.Cluster) {
		c.KeepPods = true
		c.Deny = func(m, path string) (int, string) {
			if m == http.MethodDelete && strings.HasSuffix(path, pod) && deletes.Add(1) > 1 {
				return http.StatusConflict, "Conflict"
			}
			return 0, ""
		}
	})
	widen(e.c)
	broken(t, in)
	unconfirmed(t, in)
}

// A Pod that somebody else removed, and that Close finds gone, may still run.
func TestForceDeletedThenClosed(t *testing.T) {
	t.Parallel()
	for name, start := range map[string]bool{"running": true, "start failed": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// The checks between the calls are held off, so that it is
			// Close that finds the Pod gone.
			e := newEnv(t, kubernetes.WithCheckInterval(time.Hour), kubernetes.WithLostAfter(3*time.Hour))
			e.c.Do(func(c *fakecluster.Cluster) {
				c.Deny = func(m, path string) (int, string) {
					if m == "WATCH" && strings.HasSuffix(path, "/work/pods") {
						return http.StatusForbidden, "Forbidden"
					}
					return 0, ""
				}
			})
			in := e.prepare(t, launch("a"))
			if start {
				if err := in.Start(t.Context()); err != nil {
					t.Fatal(err)
				}
				e.c.Remove(e.pod(t))
				if err := in.Close(t.Context()); err != nil {
					t.Fatal(err)
				}
			} else {
				// The Pod goes just after the gate was let go.
				pod := e.pod(t)
				instance := fakecluster.Labels(e.c.Get(pod), "metadata", "labels")["go-x-workload/instance"]
				var removed atomic.Bool
				e.c.Do(func(c *fakecluster.Cluster) {
					c.Deny = func(m, path string) (int, string) {
						if m == "WATCH" && strings.HasSuffix(path, "/work/pods") {
							return http.StatusForbidden, "Forbidden"
						}
						if m == http.MethodGet && strings.HasSuffix(path, pod) && e.c.Started(instance) && !removed.Swap(true) {
							e.c.Remove(pod)
						}
						return 0, ""
					}
				})
				if err := in.Start(t.Context()); err == nil {
					t.Fatal("Start passed")
				}
			}
			broken(t, in)
			unconfirmed(t, in)
		})
	}
}

// A deletion that somebody else had asked for may be one that no kubelet
// answers, also when the platform could not read the Pod before its own.
func TestUnreadPodBeingDeletedByOthers(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	in := e.running(t, launch("a"))
	pod := e.pod(t)
	var reads atomic.Bool
	e.c.Do(func(c *fakecluster.Cluster) {
		c.Deny = func(m, path string) (int, string) {
			if m == http.MethodGet && strings.HasSuffix(path, pod) && reads.Load() {
				return http.StatusServiceUnavailable, "ServiceUnavailable"
			}
			return 0, ""
		}
	})
	reads.Store(true)
	e.c.Change(pod, func(o fakecluster.Object) {
		fakecluster.Map(o, "metadata")["deletionTimestamp"] = "2000-01-01T00:00:00Z"
	})
	if err := in.Close(context.Background()); err == nil {
		reads.Store(false)
		unconfirmed(t, in)
		return
	}
	// Close could not see the Pod go; it can once reads answer again.
	reads.Store(false)
	if err := in.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	broken(t, in)
	unconfirmed(t, in)
}

// slowPods holds back the reads of one Pod once hung says so, and notes when
// the first deletion of it leaves.
type slowPods struct {
	pod   atomic.Value
	hung  func() bool
	first atomic.Int64
}

func (s *slowPods) RoundTrip(q *http.Request) (*http.Response, error) {
	if path, _ := s.pod.Load().(string); path != "" && strings.HasSuffix(q.URL.Path, path) && s.hung() {
		switch q.Method {
		case http.MethodGet:
			<-q.Context().Done()
			return nil, q.Context().Err()
		case http.MethodDelete:
			s.first.CompareAndSwap(0, time.Now().UnixNano())
		}
	}
	return http.DefaultTransport.RoundTrip(q)
}

// A read of the Pod that hangs does not hold its deletion back for a whole
// call timeout.
func TestHungReadDoesNotHoldTheDeletion(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	var in isolation.Instance
	// From the break on, so that the check that finds it is not held up.
	slow := &slowPods{hung: func() bool {
		select {
		case <-in.Broken():
			return true
		default:
			return false
		}
	}}
	to := kubernetes.API{URL: e.c.URL(), Client: &http.Client{Transport: slow}}
	p := platformAt(t, to, e.gw, e.network, kubernetes.WithCallTimeout(time.Minute), kubernetes.WithLostAfter(3*time.Minute))
	var err error
	if in, err = p.Prepare(t.Context(), launch("a")); err != nil {
		t.Fatal(err)
	}
	if err := in.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	pod := e.pod(t)
	slow.pod.Store(pod)
	began := time.Now()
	widen(e.c)
	gone(t, e.c, pod, 30*time.Second)
	if after := time.Duration(slow.first.Load() - began.UnixNano()); after > 20*time.Second {
		t.Errorf("the deletion left after %v", after)
	}
}

type blockingLog struct{ release chan struct{} }

// Enabled leaves out what Prepare and Start themselves log, which waits for
// the handler like any call of the caller.
func (blockingLog) Enabled(_ context.Context, l slog.Level) bool { return l >= slog.LevelWarn }

func (b blockingLog) Handle(context.Context, slog.Record) error {
	<-b.release
	return nil
}
func (b blockingLog) WithAttrs([]slog.Attr) slog.Handler { return b }
func (b blockingLog) WithGroup(string) slog.Handler      { return b }

// A log handler that does not return keeps neither the stop from being
// repeated nor Close from returning.
func TestBlockingLogHandler(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	e := newEnv(t, kubernetes.WithLogger(slog.New(blockingLog{release})))
	in := e.running(t, launch("a"))
	pod := e.pod(t)
	var deletes atomic.Int32
	e.c.Do(func(c *fakecluster.Cluster) {
		c.Deny = func(m, path string) (int, string) {
			if m == http.MethodDelete && strings.HasSuffix(path, pod) && deletes.Add(1) == 1 {
				return http.StatusServiceUnavailable, "ServiceUnavailable"
			}
			return 0, ""
		}
	})
	widen(e.c)
	broken(t, in)
	gone(t, e.c, pod, 20*time.Second)
	if err := in.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
}
