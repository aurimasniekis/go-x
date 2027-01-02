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

var errSpoiled = errors.New("spoiled")

// spoil breaks one clause of the contract. Every field is optional.
type spoil struct {
	capabilities func(c isolation.Capabilities) (isolation.Capabilities, error)
	validate     func(w *wrapped, ctx context.Context, p isolation.Profile) (isolation.Report, error)
	prepare      func(w *wrapped, ctx context.Context, l isolation.Launch) (isolation.Instance, error)
	sweep        func(w *wrapped, ctx context.Context, keep func(string, int64) bool) (int, error)

	start  func(in *spoiled, ctx context.Context) error
	wait   func(in *spoiled, ctx context.Context) (int, error)
	logs   func(in *spoiled, ctx context.Context, stdout io.Writer) error
	close  func(in *spoiled, ctx context.Context) error
	broken func(in *spoiled) <-chan struct{}
	report func(r isolation.Report) isolation.Report

	validateNone func(w *wrapped, ctx context.Context, p isolation.Profile) (isolation.Report, error)
	prepareNone  func(w *wrapped, ctx context.Context, l isolation.Launch) (isolation.Instance, error)
	follow       func(in *spoiled, ctx context.Context, stdout, stderr io.Writer) error

	fixture func(w *wrapped, f *Fixture)
}

// wrapped is a fake with a spoil.
type wrapped struct {
	*Fake
	spoil spoil
}

// spoiled is its instance.
type spoiled struct {
	isolation.Instance
	w *wrapped
	l isolation.Launch
}

// add makes an object appear.
func (w *wrapped) add(name, id string, generation int64) {
	w.s.mu.Lock()
	defer w.s.mu.Unlock()
	w.s.objects[name] = Object{Name: name, ID: id, Generation: generation}
}

// drop removes the objects that match.
func (w *wrapped) drop(match func(Object) bool) {
	w.s.mu.Lock()
	defer w.s.mu.Unlock()
	for name, o := range w.s.objects {
		if match(o) {
			delete(w.s.objects, name)
		}
	}
}

func (w *wrapped) of(id string) func(Object) bool {
	return func(o Object) bool { return o.ID == id }
}

func (w *wrapped) Capabilities(ctx context.Context) (isolation.Capabilities, error) {
	c, err := w.Fake.Capabilities(ctx)
	if w.spoil.capabilities != nil {
		return w.spoil.capabilities(c)
	}
	return c, err
}

func (w *wrapped) Validate(ctx context.Context, p isolation.Profile) (isolation.Report, error) {
	if w.spoil.validate != nil {
		return w.spoil.validate(w, ctx, p)
	}
	return w.Fake.Validate(ctx, p)
}

func (w *wrapped) ValidateNoNetwork(ctx context.Context, p isolation.Profile) (isolation.Report, error) {
	if w.spoil.validateNone != nil {
		return w.spoil.validateNone(w, ctx, p)
	}
	return w.Fake.ValidateNoNetwork(ctx, p)
}

// plainNone prepares without a network and without the spoil of it.
func (w *wrapped) plainNone(ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
	in, err := w.Fake.PrepareNoNetwork(ctx, l)
	if err != nil {
		return nil, err
	}
	return &spoiled{Instance: in, w: w, l: l}, nil
}

func (w *wrapped) PrepareNoNetwork(ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
	if w.spoil.prepareNone != nil {
		return w.spoil.prepareNone(w, ctx, l)
	}
	return w.plainNone(ctx, l)
}

func (in *spoiled) FollowLogs(ctx context.Context, stdout, stderr io.Writer) error {
	if in.w.spoil.follow != nil {
		return in.w.spoil.follow(in, ctx, stdout, stderr)
	}
	return in.followPlain(ctx, stdout, stderr)
}

// followPlain follows without the spoil of it.
func (in *spoiled) followPlain(ctx context.Context, stdout, stderr io.Writer) error {
	f, ok := in.Instance.(isolation.LogFollower)
	if !ok {
		return errSpoiled
	}
	return f.FollowLogs(ctx, stdout, stderr)
}

// plain prepares without the spoil of Prepare.
func (w *wrapped) plain(ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
	in, err := w.Fake.Prepare(ctx, l)
	if err != nil {
		return nil, err
	}
	return &spoiled{Instance: in, w: w, l: l}, nil
}

func (w *wrapped) Prepare(ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
	if w.spoil.prepare != nil {
		return w.spoil.prepare(w, ctx, l)
	}
	return w.plain(ctx, l)
}

func (w *wrapped) Sweep(ctx context.Context, keep func(string, int64) bool) (int, error) {
	if w.spoil.sweep != nil {
		return w.spoil.sweep(w, ctx, keep)
	}
	return w.Fake.Sweep(ctx, keep)
}

func (in *spoiled) Start(ctx context.Context) error {
	if in.w.spoil.start != nil {
		return in.w.spoil.start(in, ctx)
	}
	return in.Instance.Start(ctx)
}

func (in *spoiled) Wait(ctx context.Context) (int, error) {
	if in.w.spoil.wait != nil {
		return in.w.spoil.wait(in, ctx)
	}
	return in.Instance.Wait(ctx)
}

func (in *spoiled) Logs(ctx context.Context, stdout, stderr io.Writer) error {
	if in.w.spoil.logs != nil {
		return in.w.spoil.logs(in, ctx, stdout)
	}
	return in.Instance.Logs(ctx, stdout, stderr)
}

func (in *spoiled) Close(ctx context.Context) error {
	if in.w.spoil.close != nil {
		return in.w.spoil.close(in, ctx)
	}
	return in.Instance.Close(ctx)
}

func (in *spoiled) Broken() <-chan struct{} {
	if in.w.spoil.broken != nil {
		return in.w.spoil.broken(in)
	}
	return in.Instance.Broken()
}

func (in *spoiled) Report() isolation.Report {
	if in.w.spoil.report != nil {
		return in.w.spoil.report(in.Instance.Report())
	}
	return in.Instance.Report()
}

// afterStart is an instance whose report holds a text only once it was started.
type afterStart struct {
	*spoiled
	started bool
	detail  string
}

func (in *afterStart) Start(ctx context.Context) error {
	err := in.spoiled.Start(ctx)
	in.started = err == nil
	return err
}

func (in *afterStart) Report() isolation.Report {
	r := in.spoiled.Report()
	if in.started {
		r.Findings[0].Detail = in.detail
	}
	return r
}

// fixture is the fixture of the spoiled platform.
func (s spoil) build() Fixture {
	w := &wrapped{Fake: NewFake(), spoil: s}
	f := w.Fixture()
	f.Platform = w
	f.Restart = func() isolation.Platform { return &wrapped{Fake: &Fake{s: w.s}, spoil: s} }
	if s.fixture != nil {
		s.fixture(w, &f)
	}
	return f
}

// afterPrepare does something to every instance that was prepared.
func afterPrepare(do func(w *wrapped, l isolation.Launch)) spoil {
	return spoil{prepare: func(w *wrapped, ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
		in, err := w.plain(ctx, l)
		if err == nil {
			do(w, l)
		}
		return in, err
	}}
}

// leftAfter leaves an object behind when Prepare fails for a launch that
// matches.
func leftAfter(match func(l isolation.Launch) bool) spoil {
	return spoil{prepare: func(w *wrapped, ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
		in, err := w.plain(ctx, l)
		if err != nil && match(l) {
			w.add("leftover", l.ID, l.Generation)
		}
		return in, err
	}}
}

func named(part string) func(isolation.Launch) bool {
	return func(l isolation.Launch) bool { return strings.Contains(l.ID, part) }
}

// second matches from the second match on.
func second(match func(isolation.Launch) bool) func(isolation.Launch) bool {
	n := 0
	return func(l isolation.Launch) bool {
		if !match(l) {
			return false
		}
		n++
		return n > 1
	}
}

// clauses has, for each clause of the contract that the suite checks, a
// platform that breaks it and the words the violation must have.
func clauses() []struct {
	rule  Rule
	want  string
	spoil spoil
} {
	// ignore lets Prepare succeed by changing the launch it is given.
	ignore := func(when func(isolation.Launch) bool, change func(*isolation.Launch)) spoil {
		return spoil{prepare: func(w *wrapped, ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
			if when(l) {
				change(&l)
			}
			return w.plain(ctx, l)
		}}
	}
	// token runs do with the gateway token of every launch that prepares.
	token := func(do func(w *wrapped, l *isolation.Launch, token string)) spoil {
		return spoil{prepare: func(w *wrapped, ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
			secret, _, err := l.GatewayToken(ctx)
			if err != nil {
				return w.plain(ctx, l)
			}
			in, err := w.plain(ctx, l)
			if err == nil {
				do(w, &l, secret)
			}
			return in, err
		}}
	}
	see := func(w *wrapped, l *isolation.Launch, text string) {
		w.s.mu.Lock()
		defer w.s.mu.Unlock()
		in := w.s.live[fakeKey{l.ID, l.Generation}]
		in.seen = append(in.seen, text)
	}
	needsToken := func(s spoil) spoil {
		s.fixture = func(_ *wrapped, f *Fixture) { f.NeedsToken = true }
		return s
	}
	return []struct {
		rule  Rule
		want  string
		spoil spoil
	}{
		{RulePreflight, "Capabilities failed", spoil{capabilities: func(c isolation.Capabilities) (isolation.Capabilities, error) {
			return c, errSpoiled
		}}},
		{RulePreflight, "Capabilities names no platform", spoil{capabilities: func(isolation.Capabilities) (isolation.Capabilities, error) {
			return isolation.Capabilities{}, nil
		}}},
		{RulePreflight, "Capabilities left extra", spoil{fixture: func(w *wrapped, _ *Fixture) {
			w.spoil.capabilities = func(c isolation.Capabilities) (isolation.Capabilities, error) {
				w.add("extra", "", 0)
				return c, nil
			}
		}}},
		{RulePreflight, "Validate failed", spoil{validate: func(*wrapped, context.Context, isolation.Profile) (isolation.Report, error) {
			return isolation.Report{}, errSpoiled
		}}},
		{RulePreflight, "Validate left extra", spoil{validate: func(w *wrapped, ctx context.Context, p isolation.Profile) (isolation.Report, error) {
			w.add("extra", "", 0)
			return w.Fake.Validate(ctx, p)
		}}},
		{RulePreflight, "the report of Validate does not satisfy the profile", spoil{validate: func(w *wrapped, ctx context.Context, p isolation.Profile) (isolation.Report, error) {
			r, err := w.Fake.Validate(ctx, p)
			r.Findings = nil
			return r, err
		}}},
		{RulePreflight, "the report of the instance does not satisfy the profile", spoil{report: func(r isolation.Report) isolation.Report {
			r.Findings = nil
			return r
		}}},
		{RulePreflight, "has no platform or no time", spoil{report: func(r isolation.Report) isolation.Report {
			r.Platform = ""
			return r
		}}},
		{RulePreflight, "Validate with a profile that excludes the platform's state succeeded", spoil{validate: func(w *wrapped, ctx context.Context, p isolation.Profile) (isolation.Report, error) {
			p.AllowStates = nil
			return w.Fake.Validate(ctx, p)
		}}},
		{RulePreflight, "Prepare with a profile that excludes the platform's state succeeded", ignore(named("state"), func(l *isolation.Launch) { l.Profile.AllowStates = nil })},
		{RulePreflight, "a Prepare refused for the platform's state left leftover", leftAfter(named("state"))},
		{RulePreflight, "Prepare of fake-preflight-preflight failed", spoil{prepare: func(*wrapped, context.Context, isolation.Launch) (isolation.Instance, error) {
			return nil, errSpoiled
		}}},
		{RulePreflight, "returned no instance and no error", spoil{prepare: func(*wrapped, context.Context, isolation.Launch) (isolation.Instance, error) {
			return nil, nil
		}}},

		{RuleWaivers, "lists the waivers", spoil{report: func(r isolation.Report) isolation.Report {
			r.Waivers = nil
			return r
		}}},
		{RuleWaivers, "Validate with a waiver without a reason succeeded", spoil{validate: func(w *wrapped, ctx context.Context, p isolation.Profile) (isolation.Report, error) {
			if p.Waive[isolation.NoVsock] == "" {
				p.Waive = nil
			}
			return w.Fake.Validate(ctx, p)
		}}},
		{RuleWaivers, "not with a RefusedError", spoil{validate: func(w *wrapped, ctx context.Context, p isolation.Profile) (isolation.Report, error) {
			r, err := w.Fake.Validate(ctx, p)
			if err != nil {
				err = errSpoiled
			}
			return r, err
		}}},
		{RuleWaivers, "refused without naming a problem", spoil{validate: func(w *wrapped, ctx context.Context, p isolation.Profile) (isolation.Report, error) {
			r, err := w.Fake.Validate(ctx, p)
			if err != nil {
				err = &isolation.RefusedError{}
			}
			return r, err
		}}},
		{RuleWaivers, "a refused Validate left extra", spoil{validate: func(w *wrapped, ctx context.Context, p isolation.Profile) (isolation.Report, error) {
			r, err := w.Fake.Validate(ctx, p)
			if err != nil {
				w.add("extra", "", 0)
			}
			return r, err
		}}},
		{RuleWaivers, "Prepare with a waiver without a reason succeeded", ignore(named("refused"), func(l *isolation.Launch) { l.Profile.Waive = nil })},
		{RuleWaivers, "a refused Prepare left leftover", leftAfter(named("refused"))},

		{RuleFailedSteps, "Validate succeeded with a canceled context", spoil{validate: func(w *wrapped, ctx context.Context, p isolation.Profile) (isolation.Report, error) {
			return w.Fake.Validate(context.WithoutCancel(ctx), p)
		}}},
		{RuleFailedSteps, "a canceled Validate left extra", spoil{validate: func(w *wrapped, ctx context.Context, p isolation.Profile) (isolation.Report, error) {
			if ctx.Err() != nil {
				w.add("extra", "", 0)
			}
			return w.Fake.Validate(ctx, p)
		}}},
		{RuleFailedSteps, "Prepare succeeded with a canceled context", spoil{prepare: func(w *wrapped, ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
			if named("canceled")(l) {
				ctx = context.WithoutCancel(ctx)
			}
			return w.plain(ctx, l)
		}}},
		{RuleFailedSteps, "a canceled Prepare left leftover", leftAfter(named("canceled"))},
		// Cleanup that uses the context of the caller removes nothing once it
		// has ended.
		{RuleFailedSteps, "a Prepare canceled halfway left leftover", leftAfter(named("midway"))},
		{RuleFailedSteps, "halfway", spoil{prepare: func(w *wrapped, ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
			if named("midway")(l) {
				l.Inject = nil
				ctx = context.WithoutCancel(ctx)
			}
			return w.plain(ctx, l)
		}}},
		{RuleFailedSteps, "Start succeeded with a canceled context", spoil{start: func(in *spoiled, ctx context.Context) error {
			return in.Instance.Start(context.WithoutCancel(ctx))
		}}},
		{RuleFailedSteps, "a canceled Start left", spoil{start: func(in *spoiled, ctx context.Context) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return in.Instance.Start(ctx)
		}}},
		{RuleFailedSteps, "Prepare of fake-failed-steps-good failed", spoil{prepare: func(w *wrapped, ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
			if len(l.Inject) > 0 {
				return nil, errSpoiled
			}
			return w.plain(ctx, l)
		}}},
		{RuleFailedSteps, "a good injection was never opened", ignore(named("good"), func(l *isolation.Launch) { l.Inject = nil })},
		{RuleFailedSteps, "Prepare succeeded with an injection that cannot be opened", ignore(named("injection"), func(l *isolation.Launch) { l.Inject = nil })},
		{RuleFailedSteps, "Prepare with an injection with a wrong checksum left leftover", leftAfter(second(named("injection")))},
		{RuleFailedSteps, "succeeded although the step", spoil{fixture: func(_ *wrapped, f *Fixture) {
			for i := range f.Failures {
				f.Failures[i].Inject = func() func() { return func() {} }
			}
		}}},
		{RuleFailedSteps, "the failed step prepare.network left leftover", leftAfter(named("failure"))},
		// A failed Start has to clean up before Close is called.
		{RuleFailedSteps, "the failed step start.process left", spoil{start: func(in *spoiled, ctx context.Context) error {
			if named("failure")(in.l) {
				in.w.add("extra", in.l.ID, in.l.Generation)
				err := in.Instance.Start(ctx)
				if err == nil {
					in.w.drop(func(o Object) bool { return o.Name == "extra" })
				}
				return err
			}
			return in.Instance.Start(ctx)
		}}},

		// Cleans up only while the context of the caller lives.
		{RuleClose, "Close with a canceled context left", spoil{close: func(in *spoiled, ctx context.Context) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return in.Instance.Close(ctx)
		}}},
		{RuleClose, "the workload runs after Close with a canceled context", spoil{close: func(in *spoiled, ctx context.Context) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			return in.Instance.Close(ctx)
		}}},
		{RuleClose, "Close left extra", afterPrepare(func(w *wrapped, l isolation.Launch) { w.add("extra", "x", 0) })},
		{RuleClose, "Close failed", spoil{close: func(in *spoiled, ctx context.Context) error {
			_ = in.Instance.Close(ctx)
			return errSpoiled
		}}},
		{RuleClose, "the workload runs after Close", spoil{fixture: func(_ *wrapped, f *Fixture) {
			f.Workload = func(context.Context, string, int64) (State, error) { return State{Started: true, Running: true}, nil }
		}}},
		{RuleClose, "Start failed", spoil{start: func(*spoiled, context.Context) error { return errSpoiled }}},
		{RuleClose, "a second Start succeeded", spoil{start: func(in *spoiled, ctx context.Context) error {
			_ = in.Instance.Start(ctx)
			return nil
		}}},
		{RuleClose, "a second Start removed or relabeled", spoil{start: func(in *spoiled, ctx context.Context) error {
			err := in.Instance.Start(ctx)
			if err != nil {
				in.w.drop(in.w.of(in.l.ID))
			}
			return err
		}}},
		{RuleClose, "a second Start stopped the workload", spoil{start: func(in *spoiled, ctx context.Context) error {
			err := in.Instance.Start(ctx)
			if err != nil {
				_ = in.w.Exit(in.l.ID, in.l.Generation, 1)
			}
			return err
		}}},
		{RuleClose, "Wait returned while the workload runs", spoil{wait: func(*spoiled, context.Context) (int, error) { return 0, nil }}},
		{RuleClose, "Logs of a running workload failed", spoil{logs: func(*spoiled, context.Context, io.Writer) error { return errSpoiled }}},

		{RuleStartRefuses, "Start after a second network succeeded", spoil{fixture: func(_ *wrapped, f *Fixture) {
			f.Changes[0].Apply = func(context.Context, isolation.Launch) error { return nil }
		}}},
		{RuleStartRefuses, "the workload was started after", spoil{fixture: func(_ *wrapped, f *Fixture) {
			f.Workload = func(context.Context, string, int64) (State, error) { return State{Started: true}, nil }
		}}},
		{RuleStartRefuses, "the refused Start left", spoil{start: func(in *spoiled, ctx context.Context) error {
			in.w.add("extra", in.l.ID, in.l.Generation)
			return in.Instance.Start(ctx)
		}}},

		{RuleBroken, "Broken returns nil", spoil{broken: func(*spoiled) <-chan struct{} { return nil }}},
		{RuleBroken, "Broken is closed before anything happened", spoil{broken: func(*spoiled) <-chan struct{} {
			c := make(chan struct{})
			close(c)
			return c
		}}},
		{RuleBroken, "the workload does not run after Start", spoil{start: func(*spoiled, context.Context) error { return nil }}},
		{RuleBroken, "Broken was not closed after", spoil{
			broken:  func(*spoiled) <-chan struct{} { return make(chan struct{}) },
			fixture: func(_ *wrapped, f *Fixture) { f.Timeout /= 10 },
		}},
		// Says that it stopped a workload that still runs.
		{RuleBroken, "still runs after Wait said that it stopped", spoil{fixture: func(_ *wrapped, f *Fixture) {
			f.Workload = func(context.Context, string, int64) (State, error) { return State{Started: true, Running: true}, nil }
		}}},
		{RuleBroken, "claims a stop that the platform could not confirm", spoil{wait: func(in *spoiled, ctx context.Context) (int, error) {
			code, err := in.Instance.Wait(ctx)
			if errors.Is(err, isolation.ErrStopUnconfirmed) {
				err = isolation.ErrBroken
			}
			return code, err
		}}},
		// Gives up on a workload that it can reach.
		{RuleBroken, "although the platform can reach it", spoil{
			wait: func(in *spoiled, ctx context.Context) (int, error) {
				code, err := in.Instance.Wait(ctx)
				return code, errors.Join(err, isolation.ErrStopUnconfirmed)
			},
			fixture: func(_ *wrapped, f *Fixture) {
				f.Workload = func(context.Context, string, int64) (State, error) { return State{Started: true, Running: true}, nil }
			},
		}},
		{RuleBroken, "Close after a lost connection, which returned nil, left", spoil{close: func(in *spoiled, ctx context.Context) error {
			_ = in.Instance.Close(ctx)
			return nil
		}}},
		{RuleBroken, "Sweep after a lost connection failed", spoil{sweep: func(*wrapped, context.Context, func(string, int64) bool) (int, error) {
			return 0, errSpoiled
		}}},
		{RuleBroken, "Sweep after a lost connection left", spoil{sweep: func(*wrapped, context.Context, func(string, int64) bool) (int, error) {
			return 0, nil
		}}},
		{RuleBroken, "the workload still runs after Sweep", spoil{fixture: func(_ *wrapped, f *Fixture) {
			f.Workload = func(context.Context, string, int64) (State, error) { return State{Started: true, Running: true}, nil }
		}}},
		{RuleBroken, "does not match ErrBroken", spoil{wait: func(in *spoiled, ctx context.Context) (int, error) {
			code, _ := in.Instance.Wait(ctx)
			return code, nil
		}}},
		{RuleBroken, "Wait did not return after", spoil{
			wait: func(_ *spoiled, ctx context.Context) (int, error) {
				<-ctx.Done()
				return 0, ctx.Err()
			},
			fixture: func(_ *wrapped, f *Fixture) { f.Timeout /= 10 },
		}},
		{RuleBroken, "Close after a second network left extra", afterPrepare(func(w *wrapped, _ isolation.Launch) { w.add("extra", "x", 0) })},

		{RuleGenerations, "is labeled", afterPrepare(func(w *wrapped, l isolation.Launch) { w.add("shared-"+l.ID, "x", 0) })},
		{RuleGenerations, "got no object of its own", afterPrepare(func(w *wrapped, l isolation.Launch) { w.drop(w.of(l.ID)) })},
		{RuleGenerations, "they share", afterPrepare(func(w *wrapped, l isolation.Launch) {
			w.drop(func(o Object) bool { return l.Generation == 2 && o.Name == "network-"+l.ID+"-2" })
		})},
		{RuleGenerations, "preparing generation 2 removed or relabeled", afterPrepare(func(w *wrapped, l isolation.Launch) {
			if l.Generation == 2 {
				w.drop(func(o Object) bool { return o.Name == "network-"+l.ID+"-1" })
			}
		})},
		{RuleGenerations, "generation 1 was prepared twice", spoil{prepare: func(w *wrapped, ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
			in, err := w.plain(ctx, l)
			if errors.Is(err, errFakeExist) {
				return nil, nil
			}
			return in, err
		}}},
		{RuleGenerations, "a refused second Prepare removed or relabeled", spoil{prepare: func(w *wrapped, ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
			in, err := w.plain(ctx, l)
			if errors.Is(err, errFakeExist) {
				w.drop(w.of(l.ID))
			}
			return in, err
		}}},
		{RuleGenerations, "closing generation 1 removed or relabeled", spoil{close: func(in *spoiled, ctx context.Context) error {
			if in.l.Generation == 1 {
				in.w.drop(in.w.of(in.l.ID))
			}
			return in.Instance.Close(ctx)
		}}},
		{RuleGenerations, "closing generation 1 left its objects", spoil{close: func(in *spoiled, ctx context.Context) error {
			if in.l.Generation == 1 {
				return nil
			}
			return in.Instance.Close(ctx)
		}}},

		{RuleSweep, "are not labeled with its ID and generation", spoil{fixture: func(w *wrapped, f *Fixture) {
			f.Objects = func(context.Context) ([]Object, error) { return nil, nil }
		}}},
		{RuleSweep, "Sweep failed", spoil{sweep: func(*wrapped, context.Context, func(string, int64) bool) (int, error) {
			return 0, errSpoiled
		}}},
		{RuleSweep, "Sweep did not ask about every workload generation", spoil{sweep: func(w *wrapped, _ context.Context, keep func(string, int64) bool) (int, error) {
			w.drop(func(o Object) bool { return strings.Contains(o.ID, "same") && o.Generation == 1 })
			return 1, nil
		}}},
		{RuleSweep, "Sweep says it removed", spoil{sweep: func(w *wrapped, ctx context.Context, keep func(string, int64) bool) (int, error) {
			n, err := w.Fake.Sweep(ctx, keep)
			return n + 1, err
		}}},
		// Removes by workload ID and ignores the generation.
		{RuleSweep, "Sweep removed or relabeled", spoil{sweep: func(w *wrapped, ctx context.Context, keep func(string, int64) bool) (int, error) {
			all, _ := w.Objects(ctx)
			gone := map[string]bool{}
			for _, o := range all {
				if !keep(o.ID, o.Generation) {
					gone[o.ID] = true
				}
			}
			w.drop(func(o Object) bool { return gone[o.ID] })
			return len(gone), nil
		}}},
		{RuleSweep, "Sweep left objects of a workload that does not run", spoil{sweep: func(w *wrapped, ctx context.Context, keep func(string, int64) bool) (int, error) {
			all, _ := w.Objects(ctx)
			for _, o := range all {
				keep(o.ID, o.Generation)
			}
			return 1, nil
		}}},
		{RuleSweep, "Sweep stopped a running workload", spoil{sweep: func(w *wrapped, ctx context.Context, keep func(string, int64) bool) (int, error) {
			n, err := w.Fake.Sweep(ctx, keep)
			_ = w.Exit("fake-sweep-same", 2, 1)
			return n, err
		}}},

		{RuleTarget, "was opened for", ignore(named("foreign"), func(l *isolation.Launch) {
			open := l.Inject[0].Open
			l.Inject[0].Open = func(ctx context.Context, _ isolation.Target) (isolation.Blob, error) {
				return open(ctx, isolation.Target{OS: "linux", Arch: "amd64"})
			}
		})},
		{RuleTarget, "never opened", spoil{fixture: func(_ *wrapped, f *Fixture) { f.Foreign.Image = "absent" }}},

		{RuleProbes, "Validate failed", spoil{validate: func(*wrapped, context.Context, isolation.Profile) (isolation.Report, error) {
			return isolation.Report{}, errSpoiled
		}}},
		{RuleProbes, "the report of Validate has network.no_host enforced without a bound_udp probe", spoil{
			validate: func(w *wrapped, ctx context.Context, p isolation.Profile) (isolation.Report, error) {
				r, err := w.Fake.Validate(ctx, p)
				return unprobed(r, isolation.NoHost), err
			},
		}},
		// Only bound_udp stands for network.no_host, unless the host routes back.
		{RuleProbes, "the report of Validate has network.no_host enforced without a bound_udp probe", spoil{
			validate: func(w *wrapped, ctx context.Context, p isolation.Profile) (isolation.Report, error) {
				r, err := w.Fake.Validate(ctx, p)
				return probedBy(r, isolation.NoHost, probe.BoundTCP), err
			},
		}},
		{RuleProbes, "the report of the instance has network.no_host enforced without a bound_udp probe", spoil{
			report: func(r isolation.Report) isolation.Report { return probedBy(r, isolation.NoHost, probe.BoundConnect) },
		}},
		{RuleProbes, "the report of the instance has network.no_host enforced without a bound_udp probe", spoil{
			fixture: func(_ *wrapped, f *Fixture) { f.HostRoutesBack = true },
			report:  func(r isolation.Report) isolation.Report { return probedBy(r, isolation.NoHost, probe.BoundTCP) },
		}},
		// bound_connect alone misses a policy that treats UDP differently.
		{RuleProbes, "the report of the instance has network.no_host enforced without a bound_udp probe", spoil{
			fixture: func(_ *wrapped, f *Fixture) { f.HostRoutesBack = true },
			report:  func(r isolation.Report) isolation.Report { return probedBy(r, isolation.NoHost, probe.BoundConnect) },
		}},
		{RuleProbes, "the report of the instance has host.no_vsock enforced without a vsock_any probe", spoil{
			fixture: func(_ *wrapped, f *Fixture) { f.HostRoutesBack = true },
			report:  func(r isolation.Report) isolation.Report { return probedBy(r, isolation.NoVsock, probe.BoundConnect) },
		}},
		{RuleProbes, "the report of the instance has host.no_vsock enforced without a vsock_any probe", spoil{
			report: func(r isolation.Report) isolation.Report { return unprobed(r, isolation.NoVsock) },
		}},

		{RuleToken, "in the environment of the launch", token(func(_ *wrapped, l *isolation.Launch, secret string) {
			if l.Env != nil {
				l.Env["TOKEN"] = secret
			}
		})},
		{RuleToken, "in the command of the launch", token(func(_ *wrapped, l *isolation.Launch, secret string) {
			if len(l.Command) > 0 {
				l.Command[0] = secret
			}
		})},
		{RuleToken, "in the name or label of an object", token(func(w *wrapped, l *isolation.Launch, secret string) {
			w.add("label-"+secret, l.ID, l.Generation)
		})},
		{RuleToken, "in what the workload can see", token(see)},
		{RuleToken, "in the report of the instance", spoil{prepare: func(w *wrapped, ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
			secret, _, _ := l.GatewayToken(ctx)
			in, err := w.plain(ctx, l)
			if err == nil {
				if s, ok := in.(*spoiled); ok {
					if fake, ok := s.Instance.(*fakeInstance); ok {
						fake.report.Findings[0].Detail = secret
					}
				}
			}
			return in, err
		}}},
		// Visible only until Start, and only from Start on.
		{RuleToken, "in what the workload can see", spoil{
			prepare: token(see).prepare,
			start: func(in *spoiled, ctx context.Context) error {
				w := in.w
				w.s.mu.Lock()
				if fake := w.s.live[fakeKey{in.l.ID, in.l.Generation}]; fake != nil {
					fake.seen = nil
				}
				w.s.mu.Unlock()
				return in.Instance.Start(ctx)
			},
		}},
		{RuleToken, "in what the workload can see", spoil{start: func(in *spoiled, ctx context.Context) error {
			err := in.Instance.Start(ctx)
			if err == nil {
				see(in.w, &in.l, suiteToken)
			}
			return err
		}}},
		{RuleToken, "in the name or label of an object", spoil{start: func(in *spoiled, ctx context.Context) error {
			err := in.Instance.Start(ctx)
			if err == nil {
				in.w.add("sidecar-"+suiteToken, in.l.ID, in.l.Generation)
			}
			return err
		}}},
		{RuleToken, "in the report of the instance", spoil{prepare: func(w *wrapped, ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
			secret, _, _ := l.GatewayToken(ctx)
			in, err := w.plain(ctx, l)
			if s, ok := in.(*spoiled); ok {
				return &afterStart{spoiled: s, detail: secret}, err
			}
			return in, err
		}}},
		{RuleToken, "in the capabilities", spoil{capabilities: func(c isolation.Capabilities) (isolation.Capabilities, error) {
			c.Notes = []string{"relay started with " + suiteToken}
			return c, nil
		}}},
		{RuleToken, "in the error of Capabilities", spoil{capabilities: func(c isolation.Capabilities) (isolation.Capabilities, error) {
			return c, errors.New("bad " + suiteToken)
		}}},
		// After a failed step, and for a generation that exists.
		{RuleToken, "in the error of Prepare", spoil{prepare: func(w *wrapped, ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
			secret, _, _ := l.GatewayToken(ctx)
			in, err := w.plain(ctx, l)
			if errors.Is(err, errFakeStep) {
				err = errors.New("bad " + secret)
			}
			return in, err
		}}},
		{RuleToken, "in the error of Prepare", spoil{prepare: func(w *wrapped, ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
			secret, _, _ := l.GatewayToken(ctx)
			in, err := w.plain(ctx, l)
			if errors.Is(err, errFakeExist) {
				err = errors.New("bad " + secret)
			}
			return in, err
		}}},
		// After a failed step, and for a second Start.
		{RuleToken, "in the error of Start", spoil{start: func(in *spoiled, ctx context.Context) error {
			err := in.Instance.Start(ctx)
			if errors.Is(err, errFakeStep) {
				err = errors.New("bad " + suiteToken)
			}
			return err
		}}},
		{RuleToken, "in the error of Start", spoil{start: func(in *spoiled, ctx context.Context) error {
			err := in.Instance.Start(ctx)
			if errors.Is(err, errFakeState) {
				err = errors.New("bad " + suiteToken)
			}
			return err
		}}},
		{RuleToken, "in the error of Start", spoil{start: func(in *spoiled, ctx context.Context) error {
			err := in.Instance.Start(ctx)
			if _, ok := errors.AsType[*isolation.RefusedError](err); ok {
				err = errors.New("bad " + suiteToken)
			}
			return err
		}}},
		{RuleToken, "in the error of Close", spoil{close: func(in *spoiled, ctx context.Context) error {
			if err := in.Instance.Close(ctx); err != nil {
				return errors.New("bad " + suiteToken)
			}
			return nil
		}}},
		{RuleToken, "in the error of Sweep", spoil{sweep: func(w *wrapped, ctx context.Context, keep func(string, int64) bool) (int, error) {
			n, err := w.Fake.Sweep(ctx, keep)
			return n, errors.Join(err, errors.New("bad "+suiteToken))
		}}},
		{RuleToken, "does not encode", spoil{report: func(r isolation.Report) isolation.Report {
			r.At = time.Date(10000, 1, 1, 0, 0, 0, 0, time.UTC)
			return r
		}}},
		{RuleToken, "in the report of Validate", spoil{validate: func(w *wrapped, ctx context.Context, p isolation.Profile) (isolation.Report, error) {
			r, err := w.Fake.Validate(ctx, p)
			r.Platform = suiteToken
			return r, err
		}}},
		{RuleToken, "in the error of Validate", spoil{validate: func(*wrapped, context.Context, isolation.Profile) (isolation.Report, error) {
			return isolation.Report{}, errors.New("bad " + suiteToken)
		}}},
		{RuleToken, "in the logs", spoil{logs: func(in *spoiled, _ context.Context, stdout io.Writer) error {
			_, err := io.WriteString(stdout, suiteToken)
			return err
		}}},
		{RuleToken, "in the error of Logs", spoil{logs: func(in *spoiled, _ context.Context, _ io.Writer) error {
			return errors.New("bad " + suiteToken)
		}}},
		{RuleToken, "in the error of Prepare", spoil{prepare: func(w *wrapped, ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
			secret, _, _ := l.GatewayToken(ctx)
			in, err := w.plain(ctx, l)
			if err != nil {
				err = errors.New("bad " + secret)
			}
			return in, err
		}}},
		{RuleToken, "in the error of Start", spoil{start: func(in *spoiled, ctx context.Context) error {
			err := in.Instance.Start(ctx)
			if err != nil {
				err = errors.New("bad " + suiteToken)
			}
			return err
		}}},
		{RuleToken, "in the error of Wait", spoil{wait: func(in *spoiled, _ context.Context) (int, error) {
			return 0, errors.New("bad " + suiteToken)
		}}},
		{RuleToken, "Prepare never asked for the gateway token", needsToken(ignore(
			func(isolation.Launch) bool { return true },
			func(l *isolation.Launch) { l.GatewayToken = nil },
		))},
		{RuleToken, "Prepare succeeded without a GatewayToken", needsToken(spoil{})},
		{RuleToken, "Prepare with a GatewayToken that fails left leftover", needsToken(leftAfter(named("required")))},
	}
}

// probedBy returns r with only a probe of the kind behind g.
func probedBy(r isolation.Report, g isolation.Guarantee, kinds ...probe.Kind) isolation.Report {
	r.Findings = slices.Clone(r.Findings)
	for i := range r.Findings {
		if r.Findings[i].Guarantee == g {
			r.Findings[i].Probes = nil
			for _, kind := range kinds {
				r.Findings[i].Probes = append(r.Findings[i].Probes, string(kind))
			}
		}
	}
	return r
}

// Where the host routes back, bound_connect and udp stand for network.no_host.
func TestProbesWithRouteBack(t *testing.T) {
	t.Parallel()

	s := spoil{
		fixture: func(_ *wrapped, f *Fixture) { f.HostRoutesBack = true },
		report: func(r isolation.Report) isolation.Report {
			return probedBy(r, isolation.NoHost, probe.BoundConnect, probe.UDP)
		},
	}
	got := results(t, func(*testing.T) Fixture { return s.build() })[RuleProbes]
	if got.Status() != Verified {
		t.Errorf("%s", got)
	}
}

// unprobed returns r with no probe behind g.
func unprobed(r isolation.Report, g isolation.Guarantee) isolation.Report {
	r.Findings = slices.Clone(r.Findings)
	for i := range r.Findings {
		if r.Findings[i].Guarantee == g {
			r.Findings[i].Probes = nil
		}
	}
	return r
}

func TestEveryClause(t *testing.T) {
	t.Parallel()

	covered := map[Rule]bool{}
	for _, tc := range slices.Concat(clauses(), offlineClauses(), laterClauses()) {
		covered[tc.rule] = true
		t.Run(string(tc.rule)+"/"+tc.want, func(t *testing.T) {
			t.Parallel()
			got := results(t, func(*testing.T) Fixture {
				f := tc.spoil.build()
				f.Launch.Env = map[string]string{"A": "1"}
				f.Launch.Command = []string{"sleep"}
				return f
			})[tc.rule]
			if got.Status() != Failed || !strings.Contains(strings.Join(got.Violations, "\n"), tc.want) {
				t.Errorf("%s\nwant a violation with %q", got, tc.want)
			}
		})
	}
	for _, rule := range Rules() {
		if !covered[rule] {
			t.Errorf("no broken platform for %s", rule)
		}
	}
}

// A violation and a missing prerequisite never quote the token, and every
// rule looks for it, not only the gateway-token one.
func TestTokenNeverPrinted(t *testing.T) {
	t.Parallel()

	leaky := spoil{close: func(in *spoiled, ctx context.Context) error {
		_ = in.Instance.Close(ctx)
		return errors.New("bad " + suiteToken)
	}}
	got := results(t, func(*testing.T) Fixture {
		f := leaky.build()
		f.Objects = func(context.Context) ([]Object, error) { return nil, errors.New("bad " + suiteToken) }
		return f
	})
	for _, r := range got {
		if strings.Contains(r.String(), suiteToken) {
			t.Errorf("the token is in %s", r)
		}
	}
	all := strings.Join(got[RuleClose].Violations, "\n")
	for _, want := range []string{"the gateway token is in the error of Close", "Close failed: bad [gateway token]"} {
		if !strings.Contains(all, want) {
			t.Errorf("%s: no %q", got[RuleClose], want)
		}
	}
}

// Each call gets a context of its own, so that Fixture.Timeout bounds it alone.
func TestContextPerCall(t *testing.T) {
	t.Parallel()

	var mu sync.Mutex
	used := map[context.Context]string{}
	var shared []string
	see := func(ctx context.Context, call string) {
		mu.Lock()
		defer mu.Unlock()
		// A context that has ended is shared on purpose.
		if ctx.Err() != nil {
			return
		}
		if before, ok := used[ctx]; ok {
			shared = append(shared, before+" and "+call)
		}
		used[ctx] = call
	}
	s := spoil{
		validate: func(w *wrapped, ctx context.Context, p isolation.Profile) (isolation.Report, error) {
			see(ctx, "Validate")
			return w.Fake.Validate(ctx, p)
		},
		prepare: func(w *wrapped, ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
			see(ctx, "Prepare")
			return w.plain(ctx, l)
		},
		sweep: func(w *wrapped, ctx context.Context, keep func(string, int64) bool) (int, error) {
			see(ctx, "Sweep")
			return w.Fake.Sweep(ctx, keep)
		},
		start: func(in *spoiled, ctx context.Context) error {
			see(ctx, "Start")
			return in.Instance.Start(ctx)
		},
		wait: func(in *spoiled, ctx context.Context) (int, error) {
			see(ctx, "Wait")
			return in.Instance.Wait(ctx)
		},
		logs: func(in *spoiled, ctx context.Context, stdout io.Writer) error {
			see(ctx, "Logs")
			return in.Instance.Logs(ctx, stdout, stdout)
		},
	}
	// The same contexts must not serve two calls in different rules either.
	for _, r := range results(t, func(*testing.T) Fixture { return s.build() }) {
		if r.Status() != Verified {
			t.Errorf("%s", r)
		}
	}
	if len(shared) > 0 {
		t.Errorf("one context for %v", shared)
	}
}

// A message recorded before the platform was given the token does not keep it.
func TestTokenRedactedLate(t *testing.T) {
	t.Parallel()

	const own = "a-token-of-the-fixture-91d4"
	early := spoil{validate: func(*wrapped, context.Context, isolation.Profile) (isolation.Report, error) {
		return isolation.Report{}, errors.New("bad " + own)
	}}
	got := results(t, func(*testing.T) Fixture {
		f := early.build()
		f.Launch.GatewayToken = func(context.Context) (string, time.Time, error) { return own, time.Time{}, nil }
		return f
	})[RulePreflight]
	if got.Status() != Failed || strings.Contains(got.String(), own) {
		t.Errorf("%s", got)
	}
}
