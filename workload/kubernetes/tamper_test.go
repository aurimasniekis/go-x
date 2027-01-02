package kubernetes_test

import (
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/fakecluster"
)

// tamper is a change to the workload's Pod that someone else makes.
var tamper = map[string]func(fakecluster.Object){
	"replaced": func(o fakecluster.Object) { fakecluster.Map(o, "metadata")["uid"] = "another" },
	"relabelled": func(o fakecluster.Object) {
		fakecluster.Map(fakecluster.Map(o, "metadata"), "labels")["extra"] = "allow-me"
	},
	"being deleted": func(o fakecluster.Object) {
		fakecluster.Map(o, "metadata")["deletionTimestamp"] = "2027-01-01T00:00:00Z"
	},
	"its container runs": func(o fakecluster.Object) {
		fakecluster.Map(o, "status")["containerStatuses"] = []any{fakecluster.Object{
			"name": "workload", "state": fakecluster.Object{"running": fakecluster.Object{}},
		}}
	},
	"ended": func(o fakecluster.Object) { fakecluster.Map(o, "status")["phase"] = "Failed" },
}

// A Pod that someone changed between Prepare and Start is refused, and the
// workload does not run.
func TestTamperedBeforeStart(t *testing.T) {
	t.Parallel()
	changes := map[string]func(fakecluster.Object){
		"another image": func(o fakecluster.Object) {
			list, _ := fakecluster.Map(o, "spec")["containers"].([]any)
			first, _ := list[0].(fakecluster.Object)
			first["image"] = "example.com/other:v1"
		},
		"the gate does not run": func(o fakecluster.Object) {
			fakecluster.Map(o, "status")["initContainerStatuses"] = []any{}
		},
	}
	maps.Copy(changes, tamper)
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			l := launch("a")
			in := e.prepare(t, l)
			if !e.c.Change("/api/v1/namespaces/work/pods/"+e.name(l), change) {
				t.Fatal("no Pod")
			}
			if err := in.Start(t.Context()); !errors.Is(err, isolation.ErrRefused) {
				t.Errorf("Start = %v", err)
			}
			if e.c.Started(e.name(l)) {
				t.Error("the workload ran")
			}
		})
	}
}

// A Pod that someone changes while the workload runs breaks it.
func TestTamperedWhileRunning(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"replaced", "relabelled", "being deleted"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			l := launch("a")
			in := e.running(t, l)
			if !e.c.Change("/api/v1/namespaces/work/pods/"+e.name(l), tamper[name]) {
				t.Fatal("no Pod")
			}
			select {
			case <-in.Broken():
			case <-time.After(10 * time.Second):
				t.Fatal("not broken")
			}
		})
	}
}
