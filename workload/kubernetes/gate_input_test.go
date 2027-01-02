package kubernetes_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/kubernetes"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/fakecluster"
)

// A kubelet that misses a change of the annotation does not fail a start: the
// input is written again, for the checks, the release and the go.
func TestMissedGateInput(t *testing.T) {
	t.Parallel()
	for name, missed := range map[string][]int{
		"the targets": {1}, "the release": {2}, "the go": {3}, "each of them": {1, 3, 5},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.c.Do(func(c *fakecluster.Cluster) { c.MissWrites = missed })
			p := platformOn(t, e.c, e.gw, e.network)
			kubernetes.SetRewrite(p, 2*time.Second)
			in, err := p.Prepare(t.Context(), launch("a"))
			if err != nil {
				t.Fatal(err)
			}
			if err := in.Start(t.Context()); err != nil {
				t.Fatal(err)
			}
			if err := in.Close(t.Context()); err != nil {
				t.Fatal(err)
			}
		})
	}
}

// Writing the input again is no answer: a gate that never reads one still
// refuses the start.
func TestGateThatNeverReads(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	all := make([]int, 100)
	for i := range all {
		all[i] = i + 1
	}
	e.c.Do(func(c *fakecluster.Cluster) { c.MissWrites = all })
	p := platformOn(t, e.c, e.gw, e.network, kubernetes.WithGateTimeout(3*time.Second), kubernetes.WithCallTimeout(2*time.Second))
	kubernetes.SetRewrite(p, 500*time.Millisecond)
	_, err := p.Prepare(t.Context(), launch("a"))
	refused(t, err, isolation.VerifiedFirst)
}

// evict writes the status of an eviction, with the workload's container in the
// state.
func evict(e *env, pod string, state fakecluster.Object) {
	e.c.Change(pod, func(o fakecluster.Object) {
		status := fakecluster.Map(o, "status")
		status["phase"], status["reason"] = "Failed", "Evicted"
		status["containerStatuses"] = []any{fakecluster.Object{"name": "workload", "state": state}}
	})
}

// kubeletEnded adds the condition that a kubelet gives a Pod that it ended.
func kubeletEnded(e *env, pod, reason string) {
	e.c.Change(pod, func(o fakecluster.Object) {
		status := fakecluster.Map(o, "status")
		status["phase"], status["reason"] = "Failed", reason
		status["conditions"] = []any{fakecluster.Object{"type": "DisruptionTarget", "status": "True", "reason": "TerminationByKubelet"}}
		status["containerStatuses"] = []any{}
	})
}

// An eviction can show before anything shows that the workload stopped: it
// then counts as stopped once the container is shown terminated.
func TestEvictionBeforeItsEvidence(t *testing.T) {
	t.Parallel()
	running := fakecluster.Object{"running": fakecluster.Object{}}
	t.Run("the kubelet says so later", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, kubernetes.WithLostAfter(8*time.Second), kubernetes.WithCallTimeout(2*time.Second))
		in := e.running(t, launch("a"))
		pod := e.pod(t)
		evict(e, pod, running)
		time.Sleep(time.Second)
		evict(e, pod, fakecluster.Object{"terminated": fakecluster.Object{"exitCode": 137}})
		stoppedByEviction(t, in)
	})
	// Without the kubelet's word, deleting the Pod would prove nothing: the
	// API server removes an ended Pod at once.
	t.Run("the kubelet never says so", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, kubernetes.WithLostAfter(4*time.Second), kubernetes.WithCallTimeout(time.Second))
		in := e.running(t, launch("a"))
		pod := e.pod(t)
		evict(e, pod, running)
		broken(t, in)
		unconfirmed(t, in)
		if _, err := in.Wait(t.Context()); !strings.Contains(err.Error(), "evicted") {
			t.Errorf("Wait = %v", err)
		}
		gone(t, e.c, pod, 20*time.Second)
	})
	// The condition of the kubelet is its word, whatever ended the Pod.
	for name, reason := range map[string]string{"an eviction": "Evicted", "a preemption": "Preempting", "a node shutdown": "Terminated"} {
		t.Run("the condition of "+name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			in := e.running(t, launch("a"))
			kubeletEnded(e, e.pod(t), reason)
			stoppedByEviction(t, in)
		})
	}
	t.Run("the container ends before the Pod says why", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		in := e.running(t, launch("a"))
		e.c.Change(e.pod(t), func(o fakecluster.Object) {
			status := fakecluster.Map(o, "status")
			status["conditions"] = []any{fakecluster.Object{"type": "DisruptionTarget", "status": "True", "reason": "TerminationByKubelet"}}
			status["containerStatuses"] = []any{fakecluster.Object{"name": "workload", "state": fakecluster.Object{"terminated": fakecluster.Object{"exitCode": 137}}}}
		})
		stoppedByEviction(t, in)
	})
}

func stoppedByEviction(t *testing.T, in isolation.Instance) {
	t.Helper()
	code, err := waitFor(t, in)
	if code != 137 || !errors.Is(err, kubernetes.ErrEvicted) || errors.Is(err, isolation.ErrBroken) {
		t.Errorf("Wait = %d, %v", code, err)
	}
}

// Checks that start to fail late do not put the end of an eviction off: the
// time counts from the eviction.
func TestEvictionBoundWithFailingChecks(t *testing.T) {
	t.Parallel()
	const lost = 12 * time.Second
	e := newEnv(t, kubernetes.WithLostAfter(lost), kubernetes.WithCallTimeout(2*time.Second))
	in := e.running(t, launch("a"))
	pod := e.pod(t)
	evict(e, pod, fakecluster.Object{"running": fakecluster.Object{}})
	at := time.Now()
	time.Sleep(lost - time.Second)
	e.c.Do(func(c *fakecluster.Cluster) {
		c.Deny = func(_, path string) (int, string) {
			if strings.HasSuffix(path, pod) {
				return http.StatusServiceUnavailable, "ServiceUnavailable"
			}
			return 0, ""
		}
	})
	broken(t, in)
	// Twice the time, less a second, without the bound.
	if after := time.Since(at); after > lost+6*time.Second {
		t.Errorf("broken after %v, lost after %v", after, lost)
	}
}
