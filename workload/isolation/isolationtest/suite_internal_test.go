package isolationtest

import (
	"context"
	"runtime"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/workload/isolation"
)

func TestFakePasses(t *testing.T) { //nolint:tparallel // Run keeps the rules of one platform in sequence
	t.Parallel()

	Run(t, func(*testing.T) Fixture { return NewFake().Fixture() })
}

func results(t *testing.T, newPlatform func(t *testing.T) Fixture) map[Rule]Result {
	t.Helper()
	all := map[Rule]Result{}
	for _, r := range Check(t, newPlatform) {
		all[r.Rule] = r
	}
	if len(all) != len(Rules()) {
		t.Fatalf("%d results, want one per rule", len(all))
	}
	return all
}

func TestMissingPrerequisites(t *testing.T) {
	t.Parallel()

	bare := results(t, func(*testing.T) Fixture {
		full := NewFake().Fixture()
		return Fixture{Platform: full.Platform, Launch: full.Launch}
	})
	for _, rule := range Rules() {
		if bare[rule].Status() != NotVerified {
			t.Errorf("without hooks: %s, want not verified", bare[rule])
		}
	}

	// Without a break of each kind, broken is not verified.
	for _, unreachable := range []bool{false, true} {
		got := results(t, func(*testing.T) Fixture {
			f := NewFake().Fixture()
			f.Breaks = slices.DeleteFunc(f.Breaks, func(c Change) bool { return c.Unreachable != unreachable })
			return f
		})
		if got[RuleBroken].Status() != NotVerified {
			t.Errorf("unreachable=%t only: %s, want not verified", unreachable, got[RuleBroken])
		}
	}

	noRestore := results(t, func(*testing.T) Fixture {
		f := NewFake().Fixture()
		for i := range f.Breaks {
			if f.Breaks[i].Restore != nil {
				f.Breaks[i].Restore = func(context.Context, isolation.Launch) error { return errSpoiled }
			}
		}
		return f
	})
	if r := noRestore[RuleBroken]; !strings.Contains(strings.Join(r.Missing, "\n"), "restoring a lost connection failed") {
		t.Errorf("%s, want a failed restore in it", r)
	}

	noRestart := results(t, func(*testing.T) Fixture {
		f := NewFake().Fixture()
		f.Restart = nil
		f.Foreign = &Foreign{Image: FakeImage, Target: isolation.Target{OS: "linux", Arch: runtime.GOARCH}}
		return f
	})
	for _, rule := range []Rule{RuleSweep, RuleTarget} {
		if noRestart[rule].Status() != NotVerified {
			t.Errorf("%s, want not verified", noRestart[rule])
		}
	}

	for name, newPlatform := range map[string]func(*testing.T) Fixture{
		"unavailable": func(*testing.T) Fixture { return Fixture{Unavailable: "no engine"} },
		"nothing":     func(*testing.T) Fixture { return Fixture{} },
		"skipped": func(t *testing.T) Fixture {
			t.Helper()
			t.Skip("no engine")
			return Fixture{}
		},
	} {
		got := results(t, newPlatform)
		for _, rule := range Rules() {
			if got[rule].Status() != NotVerified {
				t.Errorf("%s: %s, want not verified", name, got[rule])
			}
		}
	}
}

// Run skips what it cannot verify instead of passing it.
func TestRunSkips(t *testing.T) { //nolint:tparallel // the subtests append to one slice
	t.Parallel()

	var skipped []bool
	for _, newPlatform := range []func(*testing.T) Fixture{
		func(*testing.T) Fixture { return Fixture{Unavailable: "no engine"} },
		func(t *testing.T) Fixture {
			t.Helper()
			t.Skip("no engine")
			return Fixture{}
		},
	} {
		t.Run("suite", func(t *testing.T) {
			Run(t, func(t *testing.T) Fixture {
				t.Helper()
				t.Cleanup(func() { skipped = append(skipped, t.Skipped()) })
				return newPlatform(t)
			})
		})
	}
	if len(skipped) != 2*len(Rules()) || slices.Contains(skipped, false) {
		t.Errorf("skipped = %v", skipped)
	}
}

func TestResultString(t *testing.T) {
	t.Parallel()

	for want, r := range map[string]Result{
		"isolation-conformance: rule=close status=verified":                        {Rule: RuleClose},
		`isolation-conformance: rule=close status=not_verified reason="no \"x\""`:  {Rule: RuleClose, Missing: []string{`no "x"`}},
		`isolation-conformance: rule=close status=failed reason="left a; no hook"`: {Rule: RuleClose, Violations: []string{"left a"}, Missing: []string{"no hook"}},
	} {
		if got := r.String(); got != want {
			t.Errorf("String() = %q, want %q", got, want)
		}
	}
}
