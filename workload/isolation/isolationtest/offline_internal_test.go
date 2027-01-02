package isolationtest

import (
	"context"
	"errors"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/probe"
)

type clause = struct {
	rule  Rule
	want  string
	spoil spoil
}

// quickly bounds the waits of a platform that the suite has to give up on.
func quickly(s spoil) spoil {
	s.fixture = func(_ *wrapped, f *Fixture) { f.Timeout = 300 * time.Millisecond }
	return s
}

// noneDoes runs do after every PrepareNoNetwork that matches when.
func noneDoes(when func(isolation.Launch) bool, do func(w *wrapped, l isolation.Launch, err error)) spoil {
	return spoil{prepareNone: func(w *wrapped, ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
		in, err := w.plainNone(ctx, l)
		if when(l) {
			do(w, l, err)
		}
		return in, err
	}}
}

// noneIgnores lets PrepareNoNetwork succeed by changing the launch.
func noneIgnores(change func(*isolation.Launch)) spoil {
	return spoil{prepareNone: func(w *wrapped, ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
		change(&l)
		return w.plainNone(ctx, l)
	}}
}

func noneValidates(change func(w *wrapped, r *isolation.Report)) spoil {
	return spoil{validateNone: func(w *wrapped, ctx context.Context, p isolation.Profile) (isolation.Report, error) {
		r, err := w.Fake.ValidateNoNetwork(ctx, p)
		change(w, &r)
		return r, err
	}}
}

// onlyNone changes the reports of instances without a network.
func onlyNone(change func(r *isolation.Report)) spoil {
	return spoil{report: func(r isolation.Report) isolation.Report {
		if r.NoNetwork {
			r.Findings = slices.Clone(r.Findings)
			change(&r)
		}
		return r
	}}
}

func offlineClauses() []clause {
	launches := func(isolation.Launch) bool { return true }
	closedChan := make(chan struct{})
	close(closedChan)

	return []clause{
		{RulePorts, "Prepare with an empty list of ports succeeded", spoil{prepare: func(w *wrapped, ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
			l.Ports = nil
			return w.plain(ctx, l)
		}}},
		{RulePorts, "PrepareNoNetwork with an empty list of ports succeeded", noneIgnores(func(l *isolation.Launch) { l.Ports = nil })},
		{RulePorts, "PrepareNoNetwork with an empty list of ports left leftover", noneDoes(launches,
			func(w *wrapped, l isolation.Launch, err error) {
				if err != nil {
					w.add("leftover", l.ID, l.Generation)
				}
			})},

		{RuleNoNetwork, "ValidateNoNetwork failed", spoil{validateNone: func(*wrapped, context.Context, isolation.Profile) (isolation.Report, error) {
			return isolation.Report{}, errSpoiled
		}}},
		{RuleNoNetwork, "the report of ValidateNoNetwork does not satisfy the profile", noneValidates(
			func(_ *wrapped, r *isolation.Report) {
				r.NoNetwork = false
				r.Findings = r.Findings[min(1, len(r.Findings)):]
			})},
		{RuleNoNetwork, "the report of ValidateNoNetwork does not say NoNetwork", noneValidates(
			func(_ *wrapped, r *isolation.Report) { r.NoNetwork = false })},
		{RuleNoNetwork, "ValidateNoNetwork left leftover", noneValidates(
			func(w *wrapped, _ *isolation.Report) { w.add("leftover", "", 0) })},
		{RuleNoNetwork, "the report of the instance does not say NoNetwork", onlyNone(
			func(r *isolation.Report) { r.NoNetwork = false })},
		{RuleNoNetwork, "the report of the instance does not satisfy the profile", onlyNone(
			func(r *isolation.Report) {
				r.Findings = append(r.Findings, isolation.Finding{Guarantee: isolation.NoRouting})
			})},
		{RuleNoNetwork, "Validate failed", spoil{validate: func(*wrapped, context.Context, isolation.Profile) (isolation.Report, error) {
			return isolation.Report{}, errSpoiled
		}}},
		{RuleNoNetwork, "the report of Validate says NoNetwork", spoil{validate: func(w *wrapped, ctx context.Context, p isolation.Profile) (isolation.Report, error) {
			r, err := w.Fake.Validate(ctx, p)
			r.NoNetwork = true
			return r, err
		}}},
		{RuleNoNetwork, "the report of an instance of Prepare says NoNetwork", spoil{report: func(r isolation.Report) isolation.Report {
			r.NoNetwork = true
			return r
		}}},
		{RuleNoNetwork, "ValidateNoNetwork with a profile that excludes the platform's state succeeded", spoil{
			validateNone: func(w *wrapped, ctx context.Context, p isolation.Profile) (isolation.Report, error) {
				p.AllowStates = nil
				return w.Fake.ValidateNoNetwork(ctx, p)
			},
		}},
		{RuleNoNetwork, "PrepareNoNetwork with a profile that excludes the platform's state succeeded", noneIgnores(
			func(l *isolation.Launch) { l.Profile.AllowStates = nil })},
		{RuleNoNetwork, "PrepareNoNetwork with ports succeeded", noneIgnores(func(l *isolation.Launch) { l.Ports = nil })},
		{RuleNoNetwork, "PrepareNoNetwork with DNS succeeded", noneIgnores(func(l *isolation.Launch) { l.DNS = false })},
		{RuleNoNetwork, "PrepareNoNetwork with a subnet succeeded", noneIgnores(func(l *isolation.Launch) { l.Subnet = isolation.Launch{}.Subnet })},
		{RuleNoNetwork, "PrepareNoNetwork with a gateway token succeeded", noneIgnores(func(l *isolation.Launch) { l.GatewayToken = nil })},
		{RuleNoNetwork, "PrepareNoNetwork with DNS left leftover", noneDoes(
			func(l isolation.Launch) bool { return l.DNS },
			func(w *wrapped, l isolation.Launch, _ error) { w.add("leftover", l.ID, l.Generation) })},
		{RuleNoNetwork, "the workload does not run after Start", spoil{start: func(*spoiled, context.Context) error { return nil }}},
		{RuleNoNetwork, "Wait for a workload that ended by itself failed", spoil{wait: func(*spoiled, context.Context) (int, error) {
			return 0, errSpoiled
		}}},
		{RuleNoNetwork, "Broken is closed for a workload that ended by itself", spoil{broken: func(*spoiled) <-chan struct{} { return closedChan }}},
		{RuleNoNetwork, "Close of a workload without a network left leftover", spoil{close: func(in *spoiled, ctx context.Context) error {
			if strings.Contains(in.l.ID, "-run") {
				in.w.add("leftover", in.l.ID, in.l.Generation)
			}
			return in.Instance.Close(ctx)
		}}},
		{RuleNoNetwork, "Sweep failed", spoil{sweep: func(*wrapped, context.Context, func(string, int64) bool) (int, error) {
			return 0, errSpoiled
		}}},
		{RuleNoNetwork, "Sweep says it removed 2", spoil{sweep: func(w *wrapped, ctx context.Context, keep func(string, int64) bool) (int, error) {
			n, err := w.Fake.Sweep(ctx, keep)
			return n + 1, err
		}}},
		{RuleNoNetwork, "Sweep of a workload without a network left", spoil{sweep: func(*wrapped, context.Context, func(string, int64) bool) (int, error) {
			return 1, nil
		}}},
		{RuleNoNetwork, "the gateway token is in the error of ValidateNoNetwork", spoil{
			validateNone: func(w *wrapped, ctx context.Context, p isolation.Profile) (isolation.Report, error) {
				r, err := w.Fake.ValidateNoNetwork(ctx, p)
				if err != nil {
					err = errors.New("bad " + suiteToken)
				}
				return r, err
			},
		}},
		{RuleNoNetwork, "the gateway token is in the report of ValidateNoNetwork", spoil{
			fixture: func(_ *wrapped, f *Fixture) {
				f.Launch.Profile.Waive = map[isolation.Guarantee]string{isolation.NoVsock: suiteToken}
			},
		}},
		{RuleNoNetwork, "the gateway token is in the error of Prepare", spoil{
			prepareNone: func(w *wrapped, ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
				in, err := w.plainNone(ctx, l)
				if err != nil {
					err = errors.New("bad " + suiteToken)
				}
				return in, err
			},
		}},

		{RuleProbes, "the report of ValidateNoNetwork has network.no_host enforced", noneValidates(
			func(_ *wrapped, r *isolation.Report) { *r = unprobed(*r, isolation.NoHost) })},
		{RuleProbes, "ValidateNoNetwork failed", spoil{validateNone: func(*wrapped, context.Context, isolation.Profile) (isolation.Report, error) {
			return isolation.Report{}, errSpoiled
		}}},
		{RuleProbes, "the report of the instance without a network has host.no_vsock enforced", onlyNone(
			func(r *isolation.Report) { *r = probedBy(*r, isolation.NoVsock, probe.Kind("vsock")) })},

		{RuleNoNetworkBroken, "Start after a network attached succeeded", spoil{start: func(in *spoiled, ctx context.Context) error {
			in.w.s.mu.Lock()
			in.w.s.live[fakeKey{in.l.ID, in.l.Generation}].changed = false
			in.w.s.mu.Unlock()
			return in.Instance.Start(ctx)
		}}},
		{RuleNoNetworkBroken, "Broken was not closed after a network attached", quickly(spoil{
			broken: func(*spoiled) <-chan struct{} { return make(chan struct{}) },
		})},

		{RuleFollowLogs, "FollowLogs succeeded before Start", spoil{follow: func(*spoiled, context.Context, io.Writer, io.Writer) error {
			return nil
		}}},
		{RuleFollowLogs, "FollowLogs blocked before Start", quickly(spoil{follow: func(_ *spoiled, ctx context.Context, _, _ io.Writer) error {
			<-ctx.Done()
			return ctx.Err()
		}})},
		{RuleFollowLogs, "FollowLogs did not write the output so far", spoil{follow: func(*spoiled, context.Context, io.Writer, io.Writer) error {
			return errSpoiled
		}}},
		// Only what there is when the call starts.
		{RuleFollowLogs, "FollowLogs did not write the later output", quickly(spoil{follow: func(in *spoiled, ctx context.Context, stdout, stderr io.Writer) error {
			if err := in.Instance.Logs(ctx, stdout, stderr); err != nil {
				return err
			}
			<-ctx.Done()
			return ctx.Err()
		}})},
		{RuleFollowLogs, "FollowLogs returned while the workload runs", spoil{follow: func(in *spoiled, ctx context.Context, stdout, stderr io.Writer) error {
			ctx, cancel := context.WithCancel(ctx)
			defer cancel()
			_ = in.followPlain(ctx, until{stdout, laterOut, nil}, until{stderr, laterErr, cancel})
			return nil
		}}},
		{RuleFollowLogs, "FollowLogs did not return after the workload ended", quickly(spoil{follow: func(in *spoiled, ctx context.Context, stdout, stderr io.Writer) error {
			if err := in.followPlain(ctx, stdout, stderr); err != nil {
				return err
			}
			<-ctx.Done()
			return ctx.Err()
		}})},
		{RuleFollowLogs, "FollowLogs of a workload that ended failed", spoil{follow: func(in *spoiled, ctx context.Context, stdout, stderr io.Writer) error {
			return errors.Join(in.followPlain(ctx, stdout, stderr), errSpoiled)
		}}},
		{RuleFollowLogs, "times to stdout, want once", spoil{follow: func(in *spoiled, ctx context.Context, stdout, stderr io.Writer) error {
			return errors.Join(in.followPlain(ctx, stdout, stderr), in.Instance.Logs(ctx, stdout, io.Discard))
		}}},
		{RuleFollowLogs, "times to stderr, want once", spoil{follow: func(in *spoiled, ctx context.Context, stdout, stderr io.Writer) error {
			return errors.Join(in.followPlain(ctx, stdout, stderr), in.Instance.Logs(ctx, io.Discard, stderr))
		}}},
		{RuleFollowLogs, "to the other stream than stdout", spoil{follow: func(in *spoiled, ctx context.Context, stdout, stderr io.Writer) error {
			return in.followPlain(ctx, io.MultiWriter(stdout, stderr), stderr)
		}}},
		{RuleFollowLogs, "FollowLogs of an ended workload failed", spoil{follow: func(in *spoiled, ctx context.Context, stdout, stderr io.Writer) error {
			ended := func() bool {
				s, _ := in.w.Workload(ctx, in.l.ID, in.l.Generation)
				return s.Started && !s.Running
			}
			if ended() {
				return errSpoiled
			}
			return in.followPlain(ctx, stdout, stderr)
		}}},
		{RuleFollowLogs, "FollowLogs did not return after its context ended", quickly(spoil{follow: func(in *spoiled, ctx context.Context, stdout, stderr io.Writer) error {
			return in.followPlain(context.WithoutCancel(ctx), stdout, stderr)
		}})},
		{RuleFollowLogs, "FollowLogs returned nil after its context ended", spoil{follow: func(in *spoiled, ctx context.Context, stdout, stderr io.Writer) error {
			err := in.followPlain(ctx, stdout, stderr)
			if errors.Is(err, context.Canceled) {
				return nil
			}
			return err
		}}},
		{RuleFollowLogs, "the gateway token is in the followed logs", spoil{follow: func(_ *spoiled, _ context.Context, stdout, _ io.Writer) error {
			_, err := io.WriteString(stdout, suiteToken)
			return err
		}}},
		{RuleFollowLogs, "the gateway token is in the error of FollowLogs", spoil{follow: func(*spoiled, context.Context, io.Writer, io.Writer) error {
			return errors.New("bad " + suiteToken)
		}}},
	}
}

// laterClauses are wrong platforms that a narrower suite would pass.
func laterClauses() []clause {
	canceled := func(err error) bool { return errors.Is(err, context.Canceled) }
	return []clause{
		{RuleNoNetwork, "the workload has a way out to a network after PrepareNoNetwork", spoil{
			fixture: func(_ *wrapped, f *Fixture) {
				f.WayOut = func(context.Context, isolation.Launch) (bool, error) { return true, nil }
			},
		}},
		{RuleNoNetwork, "the workload has a way out to a network after Start", spoil{
			fixture: func(w *wrapped, f *Fixture) {
				wayOut := f.WayOut
				f.WayOut = func(ctx context.Context, l isolation.Launch) (bool, error) {
					s, _ := w.Workload(ctx, l.ID, l.Generation)
					got, err := wayOut(ctx, l)
					return got || s.Running, err
				}
			},
		}},
		{RuleNoNetwork, "the failed step prepare.files without a network left leftover", noneDoes(
			func(isolation.Launch) bool { return true },
			func(w *wrapped, l isolation.Launch, err error) {
				if err != nil && strings.Contains(err.Error(), "prepare.files") {
					w.add("leftover", l.ID, l.Generation)
				}
			})},
		{RuleNoNetwork, "a canceled PrepareNoNetwork left leftover", noneDoes(
			func(isolation.Launch) bool { return true },
			func(w *wrapped, l isolation.Launch, err error) {
				if canceled(err) {
					w.add("leftover", l.ID, l.Generation)
				}
			})},
		{RuleNoNetwork, "a generation without a network was prepared twice", spoil{
			prepareNone: func(w *wrapped, ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
				w.s.mu.Lock()
				delete(w.s.live, fakeKey{l.ID, l.Generation})
				w.s.mu.Unlock()
				return w.plainNone(ctx, l)
			},
		}},
		{RuleNoNetwork, "a good injection was never opened without a network", noneIgnores(
			func(l *isolation.Launch) { l.Inject = nil })},
		{RuleNoNetwork, "ValidateNoNetwork with a waiver without a reason succeeded", spoil{
			validateNone: func(w *wrapped, ctx context.Context, p isolation.Profile) (isolation.Report, error) {
				r, err := w.Fake.ValidateNoNetwork(ctx, p)
				if len(p.Waive) > 0 {
					err = nil
				}
				return r, err
			},
		}},
		{RuleNoNetwork, "a canceled Start without a network left", spoil{start: func(in *spoiled, ctx context.Context) error {
			if in.Instance.Report().NoNetwork && ctx.Err() != nil {
				return ctx.Err()
			}
			return in.Instance.Start(ctx)
		}}},
		{RuleNoNetwork, "Close with a canceled context without a network left", spoil{close: func(in *spoiled, ctx context.Context) error {
			if in.Instance.Report().NoNetwork && ctx.Err() != nil {
				return ctx.Err()
			}
			return in.Instance.Close(ctx)
		}}},

		// The last output is lost.
		{RuleFollowLogs, "wrote \"isolationtest-last-stdout\" 0 times", spoil{follow: func(in *spoiled, ctx context.Context, stdout, stderr io.Writer) error {
			return in.followPlain(ctx, without{stdout, lastOut}, stderr)
		}}},
		// It gives up when the workload is silent for a while.
		{RuleFollowLogs, "FollowLogs returned while the workload runs", spoil{follow: func(in *spoiled, ctx context.Context, stdout, stderr io.Writer) error {
			quiet, cancel := context.WithCancel(ctx)
			defer cancel()
			timer := time.AfterFunc(200*time.Millisecond, cancel)
			bump := writes(func() { timer.Reset(200 * time.Millisecond) })
			err := in.followPlain(quiet, io.MultiWriter(stdout, bump), io.MultiWriter(stderr, bump))
			if ctx.Err() == nil && canceled(err) {
				return nil
			}
			return err
		}}},
		{RuleFollowLogs, "a second FollowLogs of a workload failed", spoil{follow: oneAtATime(true)}},
		{RuleFollowLogs, "FollowLogs did not write the output so far to a second call", spoil{follow: oneAtATime(false)}},
		// OneLog is set, and the streams are apart.
		{RuleFollowLogs, "FollowLogs did not write the output so far", spoil{
			fixture: func(_ *wrapped, f *Fixture) { f.OneLog, f.Timeout = true, 300*time.Millisecond },
		}},
	}
}

// oneAtATime follows for one caller only. A second one is refused at once, or
// with late follows and then fails.
func oneAtATime(late bool) func(*spoiled, context.Context, io.Writer, io.Writer) error {
	var mu sync.Mutex
	busy := map[*spoiled]bool{}
	return func(in *spoiled, ctx context.Context, stdout, stderr io.Writer) error {
		mu.Lock()
		second := busy[in]
		busy[in] = true
		mu.Unlock()
		if second {
			if !late {
				return errSpoiled
			}
			return errors.Join(in.followPlain(ctx, stdout, stderr), errSpoiled)
		}
		defer func() {
			mu.Lock()
			defer mu.Unlock()
			busy[in] = false
		}()
		return in.followPlain(ctx, stdout, stderr)
	}
}

// without drops what is written with line in it.
type without struct {
	to   io.Writer
	line string
}

func (w without) Write(p []byte) (int, error) {
	if _, err := io.WriteString(w.to, strings.ReplaceAll(string(p), w.line, "")); err != nil {
		return 0, err
	}
	return len(p), nil
}

// writes calls a function at each write.
type writes func()

func (w writes) Write(p []byte) (int, error) {
	w()
	return len(p), nil
}

// A platform that builds a network and sets NoNetwork from the request is
// caught by what Fixture.WayOut reads.
func TestBuildsANetworkAnyway(t *testing.T) {
	t.Parallel()

	liar := spoil{prepareNone: func(w *wrapped, ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
		if l.Ports != nil || l.DNS || l.Subnet.IsValid() || l.GatewayToken != nil {
			return nil, errSpoiled
		}
		in, err := w.plain(ctx, l)
		if err != nil {
			return nil, err
		}
		built, ok := in.(*spoiled)
		if !ok {
			return nil, errSpoiled
		}
		return claimsNone{built}, nil
	}}
	got := results(t, func(*testing.T) Fixture { return liar.build() })[RuleNoNetwork]
	if got.Status() != Failed || !strings.Contains(strings.Join(got.Violations, "\n"), "a way out to a network") {
		t.Error(got)
	}

	// Without the hook nothing shows it, and the rule says so.
	got = results(t, func(*testing.T) Fixture {
		f := liar.build()
		f.WayOut = nil
		return f
	})[RuleNoNetwork]
	if got.Status() == Verified || !strings.Contains(strings.Join(got.Missing, "\n"), "no WayOut hook") {
		t.Error(got)
	}
}

// claimsNone is an instance with a network whose report says it has none.
type claimsNone struct{ *spoiled }

func (c claimsNone) Report() isolation.Report {
	r := c.spoiled.Report()
	r.NoNetwork = true
	r.Findings = slices.DeleteFunc(slices.Clone(r.Findings), func(f isolation.Finding) bool {
		return strings.HasPrefix(string(f.Guarantee), "gateway.") || f.Guarantee == isolation.NoRouting
	})
	return r
}

// With OneLog every line is wanted on stdout, once.
func TestOneLog(t *testing.T) {
	t.Parallel()

	merged := spoil{
		follow: func(in *spoiled, ctx context.Context, stdout, _ io.Writer) error {
			return in.followPlain(ctx, stdout, stdout)
		},
		fixture: func(_ *wrapped, f *Fixture) { f.OneLog = true },
	}
	if got := results(t, func(*testing.T) Fixture { return merged.build() })[RuleFollowLogs]; got.Status() != Verified {
		t.Error(got)
	}
}

// almost means to have both interfaces, and one signature of each is wrong.
type almost struct {
	isolation.Platform
	f *Fake
}

func (a almost) ValidateNoNetwork(ctx context.Context, p isolation.Profile) (isolation.Report, error) {
	return a.f.ValidateNoNetwork(ctx, p)
}

func (a almost) PrepareNoNetwork(ctx context.Context, l *isolation.Launch) (isolation.Instance, error) {
	return a.f.PrepareNoNetwork(ctx, *l)
}

// Hooks of an interface that the platform does not have fail its rules, each
// hook on its own.
func TestHooksWithoutInterface(t *testing.T) { //nolint:tparallel // Check keeps the rules of one platform in sequence
	t.Parallel()

	change := Change{Name: "a change", Apply: func(context.Context, isolation.Launch) error { return nil }}
	wayOut := func(context.Context, isolation.Launch) (bool, error) { return false, nil }
	write := func(context.Context, isolation.Launch, string, string) error { return nil }
	exit := func(context.Context, isolation.Launch) error { return nil }
	offlineRules := []Rule{RulePorts, RuleNoNetwork, RuleNoNetworkBroken}
	for _, tc := range []struct {
		name  string
		hook  func(f *Fixture)
		fails []Rule
	}{
		{"NoNetworkChanges", func(f *Fixture) { f.NoNetworkChanges = []Change{change} }, offlineRules},
		{"WayOut", func(f *Fixture) { f.WayOut = wayOut }, offlineRules},
		{"Write", func(f *Fixture) { f.Write = write }, []Rule{RuleFollowLogs}},
		{"OneLog", func(f *Fixture) { f.OneLog = true }, []Rule{RuleFollowLogs}},
		{"Exit", func(f *Fixture) { f.Exit = exit }, []Rule{RuleFollowLogs}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var failed []Rule
			for _, r := range Check(t, func(*testing.T) Fixture {
				fake := NewFake()
				f := fake.Fixture()
				f.Platform = almost{fake.Basic(), fake}
				f.Restart = fake.Basic
				f.NoNetworkChanges, f.WayOut, f.Write, f.Exit = nil, nil, nil, nil
				tc.hook(&f)
				return f
			}) {
				if r.Status() != Verified {
					failed = append(failed, r.Rule)
					if r.Status() != Failed {
						t.Error(r)
					}
				}
			}
			if !slices.Equal(failed, tc.fails) {
				t.Errorf("failed %v, want %v", failed, tc.fails)
			}
		})
	}
}

// until is a writer that calls stop once it was given line.
type until struct {
	to   io.Writer
	line string
	stop context.CancelFunc
}

func (u until) Write(p []byte) (int, error) {
	n, err := u.to.Write(p)
	if u.stop != nil && strings.Contains(string(p), u.line) {
		u.stop()
	}
	return n, err
}

// A hook or a change that is missing or fails makes a new rule not verified.
func TestMissingNewPrerequisites(t *testing.T) {
	t.Parallel()

	fails := func(context.Context, isolation.Launch) error { return errSpoiled }
	for _, tc := range []struct {
		name  string
		rule  Rule
		want  string
		spoil func(f *Fixture)
	}{
		{"no Write", RuleFollowLogs, "no Write or no Exit hook", func(f *Fixture) { f.Write = nil }},
		{"no Exit to follow", RuleFollowLogs, "no Write or no Exit hook", func(f *Fixture) { f.Exit = nil }},
		{"no Exit", RuleNoNetwork, "no Exit hook", func(f *Fixture) { f.Exit = nil }},
		{"Exit fails", RuleNoNetwork, "Exit hook failed", func(f *Fixture) { f.Exit = fails }},
		{"Exit fails when following", RuleFollowLogs, "Exit hook failed", func(f *Fixture) { f.Exit = fails }},
		{"Write fails", RuleFollowLogs, "Write hook failed", func(f *Fixture) {
			f.Write = func(context.Context, isolation.Launch, string, string) error { return errSpoiled }
		}},
		{"Write fails later", RuleFollowLogs, "Write hook failed", func(f *Fixture) {
			write := f.Write
			f.Write = func(ctx context.Context, l isolation.Launch, out, errOut string) error {
				if out == laterOut {
					return errSpoiled
				}
				return write(ctx, l, out, errOut)
			}
		}},
		{"no Restart", RuleNoNetwork, "no Restart hook", func(f *Fixture) { f.Restart = nil }},
		{"no WayOut", RuleNoNetwork, "no WayOut hook", func(f *Fixture) { f.WayOut = nil }},
		{"WayOut fails", RuleNoNetwork, "WayOut hook failed", func(f *Fixture) {
			f.WayOut = func(context.Context, isolation.Launch) (bool, error) { return false, errSpoiled }
		}},
		{"WayOut never finds one", RuleNoNetwork, "so it shows nothing", func(f *Fixture) {
			f.WayOut = func(context.Context, isolation.Launch) (bool, error) { return false, nil }
		}},
		{"no step of Prepare", RuleNoNetwork, "no Failure makes PrepareNoNetwork fail", func(f *Fixture) {
			f.Failures = slices.DeleteFunc(f.Failures, func(x Failure) bool { return x.Operation == OpPrepare })
		}},
		{"no changes", RuleNoNetworkBroken, "no NoNetworkChanges", func(f *Fixture) { f.NoNetworkChanges = nil }},
		{"only unreachable changes", RuleNoNetworkBroken, "no NoNetworkChanges", func(f *Fixture) {
			f.NoNetworkChanges = []Change{f.Breaks[1]}
		}},
		{"a change that fails", RuleNoNetworkBroken, "change nothing failed", func(f *Fixture) {
			f.NoNetworkChanges = []Change{{Name: "nothing", Apply: fails}}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := results(t, func(*testing.T) Fixture {
				f := NewFake().Fixture()
				tc.spoil(&f)
				return f
			})[tc.rule]
			if got.Status() != NotVerified || !strings.Contains(strings.Join(got.Missing, "\n"), tc.want) {
				t.Errorf("%s\nwant it not verified for %q", got, tc.want)
			}
		})
	}
}

// A change that cuts the platform off applies to a running workload only.
func TestUnreachableNoNetworkChange(t *testing.T) { //nolint:tparallel // Check keeps the rules of one platform in sequence
	t.Parallel()

	for _, r := range Check(t, func(*testing.T) Fixture {
		f := NewFake().Fixture()
		f.NoNetworkChanges = append(f.NoNetworkChanges, f.Breaks[1])
		return f
	}) {
		if r.Status() != Verified {
			t.Errorf("%s", r)
		}
	}
}

// A platform from before the optional interfaces is not judged by their rules:
// they have a line that says not_verified, and no subtest and no result, so
// that a suite which passed still does.
func TestWithoutOptionalInterfaces(t *testing.T) { //nolint:tparallel // the subtest's count is read after it
	t.Parallel()

	basic := func(*testing.T) Fixture {
		fake := NewFake()
		f := fake.Fixture()
		f.Platform = fake.Basic()
		f.Restart = fake.Basic
		f.NoNetworkChanges, f.WayOut, f.Write, f.Exit = nil, nil, nil, nil
		return f
	}
	optional := []Rule{RulePorts, RuleNoNetwork, RuleNoNetworkBroken, RuleFollowLogs}
	got := Check(t, basic)
	if len(got) != len(Rules())-len(optional) {
		t.Errorf("%d results", len(got))
	}
	for _, r := range got {
		if slices.Contains(optional, r.Rule) || r.Status() != Verified {
			t.Errorf("%s", r)
		}
	}

	var rules, skipped int
	t.Run("run", func(t *testing.T) {
		Run(t, func(t *testing.T) Fixture {
			t.Helper()
			rules++
			t.Cleanup(func() {
				if t.Skipped() {
					skipped++
				}
			})
			return basic(t)
		})
	})
	if rules != len(Rules())-len(optional) || skipped != 0 {
		t.Errorf("Run made %d subtests, %d skipped", rules, skipped)
	}

	// Asked about such a rule alone, it says not verified.
	for _, rule := range optional {
		res := evaluate(t, rule, basic, &support{})
		if res.Status() != NotVerified {
			t.Errorf("%s", res)
		}
	}
}
