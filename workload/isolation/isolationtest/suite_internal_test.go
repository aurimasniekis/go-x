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

// A fake broken on purpose for a rule fails that rule.
func TestBrokenPlatformsFail(t *testing.T) {
	t.Parallel()

	tests := map[Rule]faults{
		RulePreflight:    {noValidateCleanup: true},
		RuleWaivers:      {hideWaivers: true},
		RuleFailedSteps:  {keepAfterFailure: true},
		RuleClose:        {keepAfterClose: true},
		RuleStartRefuses: {ignoreChanges: true},
		RuleBroken:       {silentBreak: true},
		RuleGenerations:  {shareGenerations: true},
		RuleSweep:        {sweepEverything: true},
		RuleTarget:       {targetOfTheProcess: true},
	}
	if len(tests) != len(Rules()) {
		t.Fatalf("%d broken platforms for %d rules", len(tests), len(Rules()))
	}
	for rule, broken := range tests {
		t.Run(string(rule), func(t *testing.T) {
			t.Parallel()
			got := results(t, func(*testing.T) Fixture {
				f := NewFake()
				f.s.faults = broken
				fixture := f.Fixture()
				// Only a silent platform makes the suite wait this long.
				if broken.silentBreak {
					fixture.Timeout /= 10
				}
				return fixture
			})
			if got[rule].Status() != Failed {
				t.Errorf("%s, want a failure", got[rule])
			}
		})
	}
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

// Failures that the fake itself cannot show.
func TestSuiteCatches(t *testing.T) {
	t.Parallel()

	tests := map[string]struct {
		rule  Rule
		spoil func(f *Fixture)
		want  string
	}{
		"a failure that changes nothing": {
			rule: RuleFailedSteps, want: "succeeded although the step",
			spoil: func(f *Fixture) {
				for i := range f.Failures {
					f.Failures[i].Inject = func() func() { return func() {} }
				}
			},
		},
		"a change that Start misses": {
			rule: RuleStartRefuses, want: "Start after nothing succeeded",
			spoil: func(f *Fixture) {
				f.Changes = []Change{{Name: "nothing", Apply: func(context.Context, isolation.Launch) error { return nil }}}
			},
		},
		"an image that cannot be found": {
			rule: RuleTarget, want: "never opened",
			spoil: func(f *Fixture) { f.Foreign.Image = "absent" },
		},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got := results(t, func(*testing.T) Fixture {
				f := NewFake().Fixture()
				tc.spoil(&f)
				return f
			})[tc.rule]
			if got.Status() != Failed || !strings.Contains(got.String(), tc.want) {
				t.Errorf("%s, want a failure about %q", got, tc.want)
			}
		})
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
