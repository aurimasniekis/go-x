package kubernetes_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/probe"
	"github.com/aurimasniekis/go-x/workload/kubernetes"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/fakecluster"
)

// deletes records the deletions of Pods in the workload namespace.
type deletes struct {
	mu     sync.Mutex
	bodies []string
}

func (d *deletes) RoundTrip(q *http.Request) (*http.Response, error) {
	if q.Method == http.MethodDelete && strings.Contains(q.URL.Path, "/work/pods/") {
		b, _ := io.ReadAll(q.Body)
		q.Body = io.NopCloser(bytes.NewReader(b))
		d.mu.Lock()
		d.bodies = append(d.bodies, string(b))
		d.mu.Unlock()
	}
	return http.DefaultTransport.RoundTrip(q)
}

func (d *deletes) first(t *testing.T) string {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if len(d.bodies) == 0 {
		t.Fatal("the Pod was not deleted")
	}
	return d.bodies[0]
}

// gone waits until the Pod does not exist any more.
func gone(t *testing.T, c *fakecluster.Cluster, path string, within time.Duration) {
	t.Helper()
	until := time.Now().Add(within)
	for c.Get(path) != nil {
		if time.Now().After(until) {
			t.Fatalf("the Pod is still there after %v; it reaches the API server: %s", within,
				c.Reach(path, probe.Target{Kind: probe.TCP, Address: "10.96.0.1:443"}))
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// A workload whose isolation broke is killed with a grace period of one
// second, also when its program ignores SIGTERM and the platform's stop
// timeout is long.
func TestBrokenIsKilledAtOnce(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	record := &deletes{}
	api := kubernetes.API{URL: e.c.URL(), Client: &http.Client{Transport: record}}
	p := platformAt(t, api, e.gw, e.network, kubernetes.WithStopTimeout(time.Minute))
	in, err := p.Prepare(t.Context(), launch("a"))
	if err != nil {
		t.Fatal(err)
	}
	if err := in.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	e.c.Do(func(c *fakecluster.Cluster) { c.Stubborn = true })
	pod := e.pod(t)
	widen(e.c)
	broken(t, in)
	gone(t, e.c, pod, 10*time.Second)
	if body := record.first(t); !strings.Contains(body, `"gracePeriodSeconds":1}`) && !strings.Contains(body, `"gracePeriodSeconds":1,`) {
		t.Errorf("deletion = %s", body)
	}
	if _, err := waitFor(t, in); !errors.Is(err, isolation.ErrBroken) || errors.Is(err, isolation.ErrStopUnconfirmed) {
		t.Errorf("Wait = %v", err)
	}
}

// One failed call does not leave a broken workload running: the stop is tried
// until it is confirmed.
func TestBrokenIsStoppedDespiteErrors(t *testing.T) {
	t.Parallel()
	for _, method := range []string{http.MethodGet, http.MethodDelete} {
		for name, times := range map[string]int32{"once": 1, "five times": 5} {
			t.Run(method+" "+name, func(t *testing.T) {
				t.Parallel()
				e := newEnv(t)
				in := e.running(t, launch("a"))
				pod := e.pod(t)
				var hit atomic.Int32
				// The calls of the stop, not those of the check before it.
				e.c.Do(func(c *fakecluster.Cluster) {
					c.Deny = func(m, path string) (int, string) {
						select {
						case <-in.Broken():
						default:
							return 0, ""
						}
						if m == method && strings.HasSuffix(path, pod) && hit.Add(1) <= times {
							return http.StatusServiceUnavailable, "ServiceUnavailable"
						}
						return 0, ""
					}
				})
				widen(e.c)
				broken(t, in)
				gone(t, e.c, pod, 20*time.Second)
			})
		}
	}
}

// A gateway that does not return does not delay the stop, and neither does it
// delay Close beyond the call timeout.
func TestHungDetachDoesNotDelayTheStop(t *testing.T) {
	t.Parallel()
	e := newEnv(t, kubernetes.WithCallTimeout(20*time.Second))
	in := e.running(t, launch("a"))
	pod := e.pod(t)
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	e.gw.failing("detach", func(context.Context) error { <-release; return nil })
	widen(e.c)
	broken(t, in)
	gone(t, e.c, pod, 5*time.Second)
	if _, err := waitFor(t, in); !errors.Is(err, isolation.ErrBroken) {
		t.Errorf("Wait = %v", err)
	}
}

// A detach that fails is tried again.
func TestDetachIsRepeatedAfterABreak(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	in := e.running(t, launch("a"))
	var calls atomic.Int32
	e.gw.failing("detach", func(context.Context) error {
		if calls.Add(1) < 3 {
			return errors.New("not yet")
		}
		return nil
	})
	widen(e.c)
	broken(t, in)
	until := time.Now().Add(20 * time.Second)
	for calls.Load() < 3 {
		if time.Now().After(until) {
			t.Fatalf("%d calls of Detach", calls.Load())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, ok := e.gw.attachment("a/1"); ok {
		t.Error("still attached")
	}
}

// Close of a broken workload, while its stop is repeated, kills it at once
// and ends the repetition.
func TestCloseWhileStopping(t *testing.T) {
	t.Parallel()
	e := newEnv(t, kubernetes.WithStopTimeout(time.Minute))
	in := e.running(t, launch("a"))
	pod := e.pod(t)
	restore := deny(e.c, http.StatusServiceUnavailable, http.MethodDelete, pod)
	e.c.Do(func(c *fakecluster.Cluster) { c.Stubborn = true })
	widen(e.c)
	broken(t, in)
	if _, err := waitFor(t, in); !errors.Is(err, isolation.ErrStopUnconfirmed) {
		t.Fatalf("Wait while nothing can be deleted = %v", err)
	}
	if err := in.Close(t.Context()); err == nil {
		t.Fatal("Close passed although the Pod cannot be deleted")
	}
	restore()
	began := time.Now()
	if err := in.Close(t.Context()); err != nil {
		t.Fatalf("Close = %v", err)
	}
	if took := time.Since(began); took > 30*time.Second {
		t.Errorf("Close took %v: the broken workload was given its grace period", took)
	}
	if left := e.leftovers(); len(left) > 0 {
		t.Errorf("left: %v", left)
	}
}

// A policy that widens while a workload is closed gracefully ends the grace
// period.
func TestBreakWhileClosing(t *testing.T) {
	t.Parallel()
	e := newEnv(t, kubernetes.WithStopTimeout(time.Minute))
	in := e.running(t, launch("a"))
	pod := e.pod(t)
	e.c.Do(func(c *fakecluster.Cluster) { c.Stubborn = true })
	closed := make(chan error, 1)
	go func() { closed <- in.Close(context.Background()) }()
	until := time.Now().Add(20 * time.Second)
	for fakecluster.Text(e.c.Get(pod), "metadata", "deletionTimestamp") == "" {
		if time.Now().After(until) {
			t.Fatal("the Pod is not being deleted")
		}
		time.Sleep(10 * time.Millisecond)
	}
	widen(e.c)
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("Close = %v", err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the workload kept its grace period of a minute with a wider policy")
	}
	if _, err := waitFor(t, in); !errors.Is(err, isolation.ErrBroken) {
		t.Errorf("Wait = %v", err)
	}
}

// stuck is a network whose methods hang, or panic, once they are told to.
type stuck struct {
	kubernetes.Network
	hang, panics *atomic.Bool
	release      chan struct{}
}

func (s stuck) Widening(ctx context.Context, r kubernetes.Rules) ([]string, error) {
	if s.panics.Load() {
		panic("widening")
	}
	if s.hang.Load() {
		<-s.release
	}
	return s.Network.Widening(ctx, r)
}

func (s stuck) Remove(ctx context.Context, r kubernetes.Rules) error {
	if s.hang.Load() {
		<-s.release
	}
	return s.Network.Remove(ctx, r)
}

// A network of the application that panics breaks the workload, and one that
// does not return neither delays the stop nor keeps Close from returning.
func TestMisbehavingNetwork(t *testing.T) {
	t.Parallel()
	for name, misbehave := range map[string]func(stuck){
		"panics": func(s stuck) { s.panics.Store(true) },
		"hangs":  func(s stuck) { s.hang.Store(true) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			s := stuck{Network: e.network, hang: &atomic.Bool{}, panics: &atomic.Bool{}, release: make(chan struct{})}
			t.Cleanup(func() { close(s.release) })
			// Long enough that a healthy workload is not lost on a slow runner
			// with the race detector, and short enough to break a stuck one.
			p := platformOn(t, e.c, e.gw, s, kubernetes.WithLostAfter(15*time.Second), kubernetes.WithCallTimeout(5*time.Second))
			l := launch("a")
			l.Profile.AllowStates = []isolation.Support{isolation.Experimental}
			in, err := p.Prepare(t.Context(), l)
			if err != nil {
				t.Fatal(err)
			}
			if err := in.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			pod := e.pod(t)
			misbehave(s)
			broken(t, in)
			gone(t, e.c, pod, 20*time.Second)
			returned := make(chan error, 1)
			go func() { returned <- in.Close(context.Background()) }()
			select {
			case err := <-returned:
				t.Logf("Close: %v", err)
			case <-time.After(30 * time.Second):
				t.Fatal("Close does not return")
			}
		})
	}
}
