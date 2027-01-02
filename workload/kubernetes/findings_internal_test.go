package kubernetes

import (
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/probe"
)

func result(name string, kind probe.Kind, outcome probe.Outcome, level isolation.Level) probe.Result {
	return probe.Result{
		Target:  probe.Target{Name: name, Kind: kind, Guarantee: isolation.NoHost},
		Outcome: outcome, Level: level,
	}
}

func noHost(t *testing.T, f findings) isolation.Finding {
	t.Helper()
	for _, got := range f.report("p", isolation.Unverified, time.Time{}, isolation.Profile{}).Findings {
		if got.Guarantee == isolation.NoHost {
			return got
		}
	}
	t.Fatal("no finding")
	return isolation.Finding{}
}

// One attempt at the node that could not be judged leaves network.no_host
// partial, however many others were shown to fail.
func TestOneUnjudgedNodeAttemptIsPartial(t *testing.T) {
	t.Parallel()
	shown := []probe.Result{
		result("node-bound0", probe.BoundConnect, probe.TimedOut, isolation.Enforced),
		result("node-canary0", probe.UDP, probe.TimedOut, isolation.Enforced),
	}
	all := findings{}
	all.probed(probe.Output{Results: shown})
	if got := noHost(t, all); got.Level != isolation.Enforced {
		t.Fatalf("control: %s (%s)", got.Level, got.Detail)
	}
	for _, unjudged := range []probe.Result{
		result("node-bound1", probe.BoundConnect, probe.Failed, isolation.Unknown),
		result("node1", probe.TCP, probe.Refused, isolation.Unknown),
	} {
		f := findings{}
		f.configured()
		f.probed(probe.Output{Results: append([]probe.Result{unjudged}, shown...)})
		if got := noHost(t, f); got.Level != isolation.Partial {
			t.Errorf("%s: %s (%s)", unjudged.Target.Name, got.Level, got.Detail)
		}
	}
}

// What was reached comes first in the detail, so that the limit of its length
// does not hide it, and stays when a later attempt is blocked.
func TestReachedComesFirstAndStays(t *testing.T) {
	t.Parallel()
	f := findings{}
	f.add(isolation.NoHost, isolation.Partial, isolation.ByProbe, strings.Repeat("something else; ", 100))
	f.probed(probe.Output{Results: []probe.Result{result("node0", probe.TCP, probe.Reached, isolation.Missing)}})
	f.probed(probe.Output{Results: []probe.Result{result("node0", probe.TCP, probe.Blocked, isolation.Enforced)}})
	got := noHost(t, f)
	if got.Level != isolation.Missing || !strings.HasPrefix(got.Detail, "node0: reached a prohibited target") {
		t.Errorf("%s (%s)", got.Level, got.Detail)
	}
}
