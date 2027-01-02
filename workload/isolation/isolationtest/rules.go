package isolationtest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"maps"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/probe"
)

func (r *run) check(rule Rule) {
	r.t.Helper()
	switch rule {
	case RulePreflight:
		r.preflight()
	case RuleWaivers:
		r.waivers()
	case RuleFailedSteps:
		r.failedSteps()
	case RuleClose:
		r.closing(r.online())
	case RuleStartRefuses:
		r.startRefuses()
	case RuleBroken:
		r.broken()
	case RuleGenerations:
		r.generations()
	case RuleSweep:
		r.sweep()
	case RuleTarget:
		r.target()
	case RuleToken:
		r.token()
	case RuleProbes:
		r.probes()
	case RulePorts:
		r.ports()
	case RuleNoNetwork:
		r.noNetwork()
	case RuleNoNetworkBroken:
		r.noNetworkBroken()
	case RuleFollowLogs:
		r.followLogs()
	}
}

// neededProbe is the probe that an Enforced guarantee needs behind it, when it
// needs one: the probes that came before it miss a way past it. Where the host
// routes back, [probe.BoundConnect] together with [probe.UDP] stands in for
// [probe.BoundUDP].
func neededProbe(g isolation.Guarantee) (probe.Kind, bool) {
	switch g {
	case isolation.NoHost:
		return probe.BoundUDP, true
	case isolation.NoVsock:
		return probe.VsockAny, true
	default:
		return "", false
	}
}

// probes checks what the reports of Validate and Prepare rest on.
func (r *run) probes() {
	left := r.leftovers()
	report, err := r.f.Platform.Validate(r.next(), r.f.Launch.Profile)
	if err != nil {
		r.violate("Validate failed: %v", err)
	} else {
		r.probed("Validate", report)
	}
	left("Validate")
	l := r.launch("probes", 1)
	if in, ok := r.prepare(r.f.Platform, l); ok {
		r.probed("the instance", in.Report())
		r.close(in)
	}
	if p, ok := r.f.Platform.(isolation.NoNetworkPlatform); ok {
		r.probesOffline(p)
	}
}

func (r *run) probesOffline(p isolation.NoNetworkPlatform) {
	left := r.leftovers()
	report, err := p.ValidateNoNetwork(r.next(), r.f.Launch.Profile)
	if err != nil {
		r.violate("ValidateNoNetwork failed: %v", err)
	} else {
		r.probed("ValidateNoNetwork", report)
	}
	left("ValidateNoNetwork")
	if in, ok := r.prepareWith(p.PrepareNoNetwork, r.offline("probes-offline", 1)); ok {
		r.probed("the instance without a network", in.Report())
		r.close(in)
	}
}

func (r *run) probed(from string, report isolation.Report) {
	for _, g := range isolation.Guarantees() {
		kind, ok := neededProbe(g)
		if !ok {
			continue
		}
		enforced := false
		var probes []string
		for _, f := range report.Findings {
			if f.Guarantee == g {
				enforced = enforced || f.Level == isolation.Enforced
				probes = append(probes, f.Probes...)
			}
		}
		has := func(k probe.Kind) bool { return slices.Contains(probes, string(k)) }
		routedBack := r.f.HostRoutesBack && kind == probe.BoundUDP && has(probe.BoundConnect) && has(probe.UDP)
		if enforced && !has(kind) && !routedBack {
			r.violate("the report of %s has %s enforced without a %s probe behind it", from, g, kind)
		}
	}
}

// launch is the launch of the fixture under an ID of this rule.
func (r *run) launch(name string, generation int64) isolation.Launch {
	l := r.f.Launch
	l.ID = strings.TrimPrefix(l.ID+"-"+string(r.res.Rule)+"-"+name, "-")
	l.Generation = generation
	l.Inject = slices.Clone(l.Inject)
	l.Env = maps.Clone(l.Env)
	if l.GatewayToken == nil {
		l.GatewayToken = func(context.Context) (string, time.Time, error) { return suiteToken, time.Time{}, nil }
	}
	l.GatewayToken = r.tokens.source(l.GatewayToken)
	return l
}

func (r *run) context() (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.t.Context(), r.f.Timeout)
}

// next is the context of one call: Fixture.Timeout bounds each on its own.
func (r *run) next() context.Context {
	ctx, cancel := r.context()
	r.t.Cleanup(cancel)
	return ctx
}

// prepare prepares l, which must succeed, and closes the instance when the
// rule ends.
func (r *run) prepare(p isolation.Platform, l isolation.Launch) (isolation.Instance, bool) {
	return r.prepareWith(p.Prepare, l)
}

// preparer is Prepare or PrepareNoNetwork of a platform.
type preparer = func(context.Context, isolation.Launch) (isolation.Instance, error)

// mode is one of the two ways to make a workload: with a network or without.
type mode struct {
	validateName, prepareName string
	suffix                    string // what a message about a workload adds
	validate                  func(context.Context, isolation.Profile) (isolation.Report, error)
	prepare                   preparer
	launch                    func(name string, generation int64) isolation.Launch
	// partial says that the mode may lack a step of Fixture.Failures.
	partial bool
}

// online is the mode of Validate and Prepare.
func (r *run) online() mode {
	return mode{
		validateName: "Validate", prepareName: "Prepare",
		validate: r.f.Platform.Validate, prepare: r.f.Platform.Prepare, launch: r.launch,
	}
}

// prepareWith is prepare with either method.
func (r *run) prepareWith(prepare preparer, l isolation.Launch) (isolation.Instance, bool) {
	ctx, cancel := r.context()
	defer cancel()
	in, err := prepare(ctx, l)
	if err != nil {
		r.violate("Prepare of %s failed: %v", l.ID, err)
		return nil, false
	}
	if in == nil {
		r.violate("Prepare of %s returned no instance and no error", l.ID)
		return nil, false
	}
	r.cleanup(in)
	return in, true
}

func (r *run) cleanup(in isolation.Instance) {
	base := context.WithoutCancel(r.t.Context())
	r.t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(base, r.f.Timeout)
		defer cancel()
		// The rule judges Close; this only tidies up.
		_ = in.Close(ctx)
	})
}

func (r *run) start(in isolation.Instance) bool {
	ctx, cancel := r.context()
	defer cancel()
	if err := in.Start(ctx); err != nil {
		r.violate("Start failed: %v", err)
		return false
	}
	return true
}

func (r *run) close(in isolation.Instance) {
	ctx, cancel := r.context()
	defer cancel()
	if err := in.Close(ctx); err != nil {
		r.violate("Close failed: %v", err)
	}
}

// objects returns what the platform holds, if the fixture can say.
func (r *run) objects() ([]Object, bool) {
	if r.f.Objects == nil {
		r.missing("no Objects hook")
		return nil, false
	}
	ctx, cancel := r.context()
	defer cancel()
	all, err := r.f.Objects(ctx)
	if err != nil {
		r.missing("Objects hook failed: " + err.Error())
		return nil, false
	}
	for _, o := range all {
		r.leak("the name or label of an object", o.Name, o.ID)
	}
	return all, true
}

// leftovers returns a function that reports what has appeared since now.
func (r *run) leftovers() func(after string) {
	before, ok := r.objects()
	return func(after string) {
		if !ok {
			return
		}
		now, ok := r.objects()
		if !ok {
			return
		}
		if added := difference(now, before); len(added) > 0 {
			r.violate("%s left %s", after, strings.Join(added, ", "))
		}
	}
}

// difference lists the names in a that are not in b.
func difference(a, b []Object) []string {
	var names []string
	for _, o := range a {
		if !slices.ContainsFunc(b, func(x Object) bool { return x.Name == o.Name }) {
			names = append(names, o.Name)
		}
	}
	slices.Sort(names)
	return names
}

// state asks what happened to a workload, if the fixture can say.
func (r *run) state(l isolation.Launch) (State, bool) {
	if r.f.Workload == nil {
		r.missing("no Workload hook")
		return State{}, false
	}
	ctx, cancel := r.context()
	defer cancel()
	s, err := r.f.Workload(ctx, l.ID, l.Generation)
	if err != nil {
		r.missing("Workload hook failed: " + err.Error())
		return State{}, false
	}
	return s, true
}

// report checks a report made for p.
func (r *run) report(from string, report isolation.Report, p isolation.Profile) {
	if err := report.Check(p); err != nil {
		r.violate("the report of %s does not satisfy the profile: %v", from, err)
	}
	if report.Platform == "" || report.At.IsZero() {
		r.violate("the report of %s has no platform or no time", from)
	}
	if want := (isolation.Report{}).WithWaivers(p).Waivers; !slices.Equal(report.Waivers, want) {
		r.violate("the report of %s lists the waivers %v, want %v", from, report.Waivers, want)
	}
}

// preflighted runs Validate and Prepare under the profile p and checks both
// reports.
func (r *run) preflighted(p isolation.Profile) {
	left := r.leftovers()
	report, err := r.f.Platform.Validate(r.next(), p)
	if err != nil {
		r.violate("Validate failed: %v", err)
	} else {
		r.report("Validate", report, p)
	}
	left("Validate")

	l := r.launch("preflight", 1)
	l.Profile = p
	if in, ok := r.prepare(r.f.Platform, l); ok {
		r.report("the instance", in.Report(), p)
		r.close(in)
	}
}

func (r *run) preflight() {
	left := r.leftovers()
	c, err := r.f.Platform.Capabilities(r.next())
	if err != nil {
		r.violate("Capabilities failed: %v", err)
	} else if c.Platform == "" {
		r.violate("Capabilities names no platform")
	}
	left("Capabilities")
	r.preflighted(r.f.Launch.Profile)
	r.excludedState()
}

// excludedState requires that a profile which does not allow the platform's
// support state is refused.
func (r *run) excludedState() {
	r.excludes("Validate", "Prepare", r.f.Platform.Validate, r.f.Platform.Prepare, r.launch("state", 1))
}

// excludes is excludedState for one pair of methods.
func (r *run) excludes(
	validateName, prepareName string,
	validate func(context.Context, isolation.Profile) (isolation.Report, error),
	prepare preparer, l isolation.Launch,
) {
	// A failure of Validate is a violation of its own, reported elsewhere.
	report, err := validate(r.next(), r.f.Launch.Profile)
	if err != nil {
		return
	}
	other := isolation.Incompatible
	if report.Support == other {
		other = isolation.Verified
	}
	p := r.f.Launch.Profile
	p.AllowStates = []isolation.Support{other}

	left := r.leftovers()
	_, err = validate(r.next(), p)
	r.refused(validateName+" with a profile that excludes the platform's state", err)
	l.Profile = p
	in, err := prepare(r.next(), l)
	if err == nil && in != nil {
		r.cleanup(in)
	}
	r.refused(prepareName+" with a profile that excludes the platform's state", err)
	left("a " + prepareName + " refused for the platform's state")
}

// withWaiver returns p with one more waiver.
func withWaiver(p isolation.Profile, g isolation.Guarantee, reason string) isolation.Profile {
	waive := map[isolation.Guarantee]string{g: reason}
	for k, v := range p.Waive {
		if k != g {
			waive[k] = v
		}
	}
	p.Waive = waive
	return p
}

func (r *run) waivers() {
	r.preflighted(withWaiver(r.f.Launch.Profile, isolation.NoVsock, "conformance suite"))
	r.blankWaiver(r.online())
}

// blankWaiver requires that a waiver without a reason refuses and leaves
// nothing.
func (r *run) blankWaiver(m mode) {
	bad := withWaiver(r.f.Launch.Profile, isolation.NoVsock, "")
	left := r.leftovers()
	_, err := m.validate(r.next(), bad)
	r.refused(m.validateName+" with a waiver without a reason", err)
	left("a refused " + m.validateName)

	l := m.launch("refused", 1)
	l.Profile = bad
	in, err := m.prepare(r.next(), l)
	if err == nil && in != nil {
		r.cleanup(in)
	}
	r.refused(m.prepareName+" with a waiver without a reason", err)
	left("a refused " + m.prepareName)
}

// refused requires a *isolation.RefusedError.
func (r *run) refused(what string, err error) {
	refused, ok := errors.AsType[*isolation.RefusedError](err)
	switch {
	case err == nil:
		r.violate("%s succeeded", what)
	case !ok:
		r.violate("%s failed with %v, not with a RefusedError", what, err)
	case len(refused.Problems) == 0:
		r.violate("%s refused without naming a problem", what)
	}
}

func (r *run) failedSteps() {
	if len(r.f.Failures) == 0 {
		r.missing("no Failures")
	}
	r.failedStepsOf(r.online())
}

// failedStepsOf is failedSteps in one mode. It returns how often a failed step
// of Prepare made it fail.
func (r *run) failedStepsOf(m mode) (failed int) {
	r.canceled(m)
	r.canceledMidway(m)
	r.canceledStart(m)
	r.goodInjection(m)
	r.badInjections(m)
	for i, failure := range r.f.Failures {
		if r.failure(m, i, failure) && failure.Operation == OpPrepare {
			failed++
		}
	}
	return failed
}

// canceled runs Validate and Prepare with a context that has ended.
func (r *run) canceled(m mode) {
	left := r.leftovers()
	ctx, cancel := context.WithCancel(r.t.Context())
	cancel()
	if _, err := m.validate(ctx, r.f.Launch.Profile); err == nil {
		r.violate("%s succeeded with a canceled context", m.validateName)
	}
	left("a canceled " + m.validateName)
	in, err := m.prepare(ctx, m.launch("canceled", 1))
	if err == nil {
		r.violate("%s succeeded with a canceled context", m.prepareName)
		if in != nil {
			r.cleanup(in)
		}
	}
	left("a canceled " + m.prepareName)
}

// canceledMidway ends the context while Prepare runs, from an injection.
func (r *run) canceledMidway(m mode) {
	left := r.leftovers()
	ctx, cancel := r.context()
	defer cancel()
	l := m.launch("midway", 1)
	l.Inject = append(l.Inject, isolation.Injection{
		Path: "/isolationtest", Mode: 0o444,
		Open: func(context.Context, isolation.Target) (isolation.Blob, error) {
			cancel()
			return isolation.Blob{}, context.Canceled
		},
	})
	in, err := m.prepare(ctx, l)
	if err == nil {
		r.violate("%s succeeded although its context was canceled halfway", m.prepareName)
		if in != nil {
			r.cleanup(in)
			r.close(in)
		}
	}
	left("a " + m.prepareName + " canceled halfway")
}

// canceledStart starts with a context that has ended.
func (r *run) canceledStart(m mode) {
	left := r.leftovers()
	l := m.launch("start", 1)
	in, ok := r.prepareWith(m.prepare, l)
	if !ok {
		return
	}
	ctx, cancel := context.WithCancel(r.t.Context())
	cancel()
	if err := in.Start(ctx); err == nil {
		r.violate("Start succeeded with a canceled context%s", m.suffix)
	} else {
		// Before Close: a failed Start removes everything itself.
		left("a canceled Start" + m.suffix)
	}
	r.close(in)
}

// goodInjection is the control of the bad ones: a platform that accepts no
// injection at all would pass those.
func (r *run) goodInjection(m mode) {
	content := []byte("content")
	file := injection(content, content)
	open := file.Open
	var opened atomic.Bool
	file.Open = func(ctx context.Context, t isolation.Target) (isolation.Blob, error) {
		opened.Store(true)
		return open(ctx, t)
	}
	l := m.launch("good", 1)
	l.Inject = append(l.Inject, file)
	in, ok := r.prepareWith(m.prepare, l)
	if !ok {
		return
	}
	if !opened.Load() {
		r.violate("a good injection was never opened%s", m.suffix)
	}
	r.close(in)
}

var errInjection = errors.New("isolationtest: this injection cannot be opened")

// injection is a file with the given content whose announced checksum is that
// of want.
func injection(content, want []byte) isolation.Injection {
	return isolation.Injection{
		Path: "/isolationtest", Mode: 0o444,
		Open: func(context.Context, isolation.Target) (isolation.Blob, error) {
			return isolation.Blob{
				Body:   io.NopCloser(bytes.NewReader(content)),
				Size:   int64(len(content)),
				SHA256: sha256.Sum256(want),
			}, nil
		},
	}
}

func (r *run) badInjections(m mode) {
	unopenable := isolation.Injection{
		Path: "/isolationtest", Mode: 0o444,
		Open: func(context.Context, isolation.Target) (isolation.Blob, error) {
			return isolation.Blob{}, errInjection
		},
	}
	for _, c := range []struct {
		name string
		in   isolation.Injection
	}{
		{"an injection that cannot be opened", unopenable},
		{"an injection with a wrong checksum", injection([]byte("content"), []byte("another"))},
	} {
		left := r.leftovers()
		l := m.launch("injection", 1)
		l.Inject = append(l.Inject, c.in)
		ctx, cancel := r.context()
		in, err := m.prepare(ctx, l)
		cancel()
		if err == nil {
			r.violate("%s succeeded with %s", m.prepareName, c.name)
			if in != nil {
				r.cleanup(in)
				r.close(in)
			}
		}
		left(m.prepareName + " with " + c.name)
	}
}

// failure injects one failure and expects the operation to fail cleanly, and
// to work again afterwards. In a partial mode it may succeed instead. It says
// whether the operation failed.
func (r *run) failure(m mode, i int, f Failure) bool {
	l := m.launch("failure"+string(rune('a'+i%26)), int64(i+1))
	left := r.leftovers()

	var err error
	switch f.Operation {
	case OpValidate:
		restore := f.Inject()
		_, err = m.validate(r.next(), l.Profile)
		restore()
	case OpPrepare:
		restore := f.Inject()
		var in isolation.Instance
		in, err = m.prepare(r.next(), l)
		restore()
		if err == nil && in != nil {
			r.cleanup(in)
			r.close(in)
		}
	case OpStart:
		in, ok := r.prepareWith(m.prepare, l)
		if !ok {
			return false
		}
		restore := f.Inject()
		err = in.Start(r.next())
		restore()
		if err != nil {
			// Before Close: a failed Start removes everything itself.
			left("the failed step " + f.Name + m.suffix)
			left = func(string) {}
		}
		r.close(in)
	default:
		r.missing("failure " + f.Name + " has an unknown operation")
		return false
	}
	if err == nil {
		if !m.partial {
			r.violate("%s succeeded although the step %s failed", f.Operation, f.Name)
		}
		return false
	}
	left("the failed step " + f.Name + m.suffix)

	l.Generation++
	if in, ok := r.prepareWith(m.prepare, l); ok {
		r.close(in)
	}
	return true
}

// closeEnded closes with a context that has ended. An error is acceptable;
// what is left, or a workload that runs, is not.
func (r *run) closeEnded(m mode, started bool) {
	left := r.leftovers()
	l := m.launch("ended", 1)
	if started {
		l.Generation = 2
	}
	in, ok := r.prepareWith(m.prepare, l)
	if !ok || (started && !r.start(in)) {
		return
	}
	ctx, cancel := context.WithCancel(r.t.Context())
	cancel()
	_ = in.Close(ctx)
	left("Close with a canceled context" + m.suffix)
	if s, ok := r.state(l); ok && s.Running {
		r.violate("the workload runs after Close with a canceled context%s", m.suffix)
	}
}

func (r *run) closing(m mode) {
	for _, started := range []bool{false, true} {
		left := r.leftovers()
		l := m.launch("close", 1)
		if started {
			l.Generation = 2
		}
		in, ok := r.prepareWith(m.prepare, l)
		if !ok || (started && !r.start(in)) {
			return
		}
		if started {
			r.startAgain(in, l)
			r.whileRunning(in)
		}
		r.close(in)
		left("Close" + m.suffix)
		r.close(in)
		if s, ok := r.state(l); ok && s.Running {
			r.violate("the workload runs after Close%s", m.suffix)
		}
	}
	r.closeEnded(m, false)
	r.closeEnded(m, true)
}

// startAgain requires that a second Start fails and changes nothing.
func (r *run) startAgain(in isolation.Instance, l isolation.Launch) {
	before, listed := r.objects()
	ctx, cancel := r.context()
	defer cancel()
	if err := in.Start(ctx); err == nil {
		r.violate("a second Start succeeded")
	}
	if listed {
		r.kept(before, "a second Start")
	}
	if s, ok := r.state(l); ok && !s.Running {
		r.violate("a second Start stopped the workload")
	}
}

// waitProbe is how long Wait is given to show that it blocks.
const waitProbe = 100 * time.Millisecond

// whileRunning requires that Wait blocks and Logs works.
func (r *run) whileRunning(in isolation.Instance) {
	ctx, cancel := context.WithTimeout(r.t.Context(), min(r.f.Timeout, waitProbe))
	defer cancel()
	if _, err := in.Wait(ctx); err == nil || ctx.Err() == nil {
		r.violate("Wait returned while the workload runs")
	}
	logs, done := r.context()
	defer done()
	if err := in.Logs(logs, io.Discard, io.Discard); err != nil {
		r.violate("Logs of a running workload failed: %v", err)
	}
}

func (r *run) startRefuses() {
	if len(r.f.Changes) == 0 {
		r.missing("no Changes")
	}
	for i, change := range r.f.Changes {
		r.refusesAfter(r.f.Platform.Prepare, r.launch("change", int64(i+1)), change)
	}
}

// refusesAfter applies a change to a prepared workload and requires that Start
// refuses.
func (r *run) refusesAfter(prepare preparer, l isolation.Launch, change Change) {
	left := r.leftovers()
	in, ok := r.prepareWith(prepare, l)
	if !ok {
		return
	}
	if err := change.Apply(r.next(), l); err != nil {
		r.missing("change " + change.Name + " failed: " + err.Error())
	} else {
		r.refused("Start after "+change.Name, in.Start(r.next()))
		if s, ok := r.state(l); ok && s.Started {
			r.violate("the workload was started after %s", change.Name)
		}
		left("the refused Start")
	}
	r.close(in)
}

func closed(c <-chan struct{}) bool {
	select {
	case <-c:
		return true
	default:
		return false
	}
}

func (r *run) broken() {
	switch unreachable := func(c Change) bool { return c.Unreachable }; {
	case len(r.f.Breaks) == 0:
		r.missing("no Breaks")
	case !slices.ContainsFunc(r.f.Breaks, unreachable):
		r.missing("no Break that is Unreachable")
	case !slices.ContainsFunc(r.f.Breaks, func(c Change) bool { return !c.Unreachable }):
		r.missing("no Break that the platform can reach the workload after")
	}
	for i, change := range r.f.Breaks {
		r.breaksAfter(r.f.Platform.Prepare, r.launch("break", int64(i+1)), change)
	}
}

// breaksAfter applies a change to a running workload and requires that it
// breaks and leaves nothing.
func (r *run) breaksAfter(prepare preparer, l isolation.Launch, change Change) {
	left := r.leftovers()
	in, ok := r.prepareWith(prepare, l)
	if !ok || !r.start(in) {
		return
	}
	r.breakOne(in, l, change)
	if change.Unreachable {
		r.removeUnreachable(in, l, change, left)
		return
	}
	r.restore(l, change)
	r.close(in)
	left("Close after " + change.Name)
}

// restore undoes a break.
func (r *run) restore(l isolation.Launch, change Change) {
	if change.Restore == nil {
		return
	}
	if err := change.Restore(r.next(), l); err != nil {
		r.missing("restoring " + change.Name + " failed: " + err.Error())
	}
}

// removeUnreachable closes a workload that the platform cannot reach, which may
// fail, and requires that Sweep removes the rest once it can be reached.
func (r *run) removeUnreachable(in isolation.Instance, l isolation.Launch, change Change, left func(string)) {
	if err := in.Close(r.next()); err == nil {
		left("Close after " + change.Name + ", which returned nil,")
	}
	r.restore(l, change)
	p := r.f.Platform
	if r.f.Restart != nil {
		p = r.f.Restart()
	}
	_, err := p.Sweep(r.next(), func(id string, generation int64) bool {
		return id != l.ID || generation != l.Generation
	})
	if err != nil {
		r.violate("Sweep after %s failed: %v", change.Name, err)
		return
	}
	left("Sweep after " + change.Name)
	if s, ok := r.state(l); ok && s.Running {
		r.violate("the workload still runs after Sweep, after %s", change.Name)
	}
}

func (r *run) breakOne(in isolation.Instance, l isolation.Launch, change Change) {
	broken := in.Broken()
	if broken == nil {
		r.violate("Broken returns nil")
		return
	}
	if closed(broken) {
		r.violate("Broken is closed before anything happened")
		return
	}
	if s, ok := r.state(l); ok && !s.Running {
		r.violate("the workload does not run after Start")
		return
	}
	if err := change.Apply(r.next(), l); err != nil {
		r.missing("break " + change.Name + " failed: " + err.Error())
		return
	}
	select {
	case <-broken:
	case <-r.next().Done():
		r.violate("Broken was not closed after %s", change.Name)
		return
	}
	// The exit code of a stopped workload is the platform's.
	ctx := r.next()
	_, err := in.Wait(ctx)
	switch {
	case ctx.Err() != nil:
		r.violate("Wait did not return after %s", change.Name)
		return
	case !errors.Is(err, isolation.ErrBroken):
		r.violate("Wait after %s returned %v, which does not match ErrBroken", change.Name, err)
		return
	}
	// A closed Broken does not say that the workload stopped; Wait does.
	unconfirmed := errors.Is(err, isolation.ErrStopUnconfirmed)
	if change.Unreachable {
		if !unconfirmed {
			r.violate("Wait after %s claims a stop that the platform could not confirm", change.Name)
		}
		return
	}
	if s, ok := r.state(l); ok && s.Running {
		if unconfirmed {
			r.violate("the workload still runs after %s, although the platform can reach it", change.Name)
		} else {
			r.violate("the workload still runs after Wait said that it stopped, after %s", change.Name)
		}
	}
}

// owned splits the objects of one workload generation from the rest.
func owned(all []Object, l isolation.Launch) []Object {
	var mine []Object
	for _, o := range all {
		if o.ID == l.ID && o.Generation == l.Generation {
			mine = append(mine, o)
		}
	}
	return mine
}

// created returns what is new since before, and requires that its labels name
// the launch.
func (r *run) created(before, now []Object, l isolation.Launch) []Object {
	var added []Object
	for _, o := range now {
		if slices.ContainsFunc(before, func(x Object) bool { return x.Name == o.Name }) {
			continue
		}
		added = append(added, o)
		if o.ID != l.ID || o.Generation != l.Generation {
			r.violate("%s, created for generation %d, is labeled %q generation %d",
				o.Name, l.Generation, o.ID, o.Generation)
		}
	}
	if len(added) == 0 {
		r.violate("generation %d got no object of its own", l.Generation)
	}
	return added
}

// kept requires that every object of want is still there, with its labels.
func (r *run) kept(want []Object, after string) {
	now, ok := r.objects()
	if !ok {
		return
	}
	var gone []string
	for _, o := range want {
		if !slices.Contains(now, o) {
			gone = append(gone, o.Name)
		}
	}
	slices.Sort(gone)
	if len(gone) > 0 {
		r.violate("%s removed or relabeled %s", after, strings.Join(gone, ", "))
	}
}

func (r *run) generations() {
	first, second := r.launch("same", 1), r.launch("same", 2)
	before, ok := r.objects()
	if !ok {
		return
	}
	one, ok := r.prepare(r.f.Platform, first)
	if !ok {
		return
	}
	middle, ok := r.objects()
	if !ok {
		return
	}
	mine := r.created(before, middle, first)
	two, ok := r.prepare(r.f.Platform, second)
	if !ok {
		return
	}
	after, ok := r.objects()
	if !ok {
		return
	}
	theirs := r.created(middle, after, second)
	// Both come from one launch, so they need as many objects each.
	if len(theirs) < len(mine) {
		r.violate("generation 2 has %d objects of its own and generation 1 has %d: they share", len(theirs), len(mine))
	}
	r.kept(mine, "preparing generation 2")

	ctx, cancel := r.context()
	defer cancel()
	if again, err := r.f.Platform.Prepare(ctx, first); err == nil {
		r.violate("generation 1 was prepared twice")
		if again != nil {
			r.cleanup(again)
		}
		return
	}
	r.kept(slices.Concat(mine, theirs), "a refused second Prepare")

	r.close(one)
	r.kept(theirs, "closing generation 1")
	if now, ok := r.objects(); ok && len(owned(now, first)) > 0 {
		r.violate("closing generation 1 left its objects")
	}
	if r.start(two) {
		r.close(two)
	}
}

// key is one workload generation.
type key struct {
	id         string
	generation int64
}

func (r *run) sweep() {
	// Two generations of one workload, of which only the newer one runs, and
	// another workload: a Sweep that goes by the ID or by the generation
	// alone takes too much.
	stale, running, other := r.launch("same", 1), r.launch("same", 2), r.launch("other", 1)
	if _, ok := r.prepare(r.f.Platform, stale); !ok {
		return
	}
	keepRunning, ok := r.prepare(r.f.Platform, running)
	if !ok || !r.start(keepRunning) {
		return
	}
	if _, ok := r.prepare(r.f.Platform, other); !ok {
		return
	}
	all, ok := r.objects()
	if !ok {
		return
	}
	spared, doomed := slices.Concat(owned(all, running), owned(all, other)), owned(all, stale)
	if len(owned(all, running)) == 0 || len(owned(all, other)) == 0 || len(doomed) == 0 {
		r.violate("the objects of a workload are not labeled with its ID and generation")
		return
	}

	p := r.f.Platform
	if r.f.Restart == nil {
		r.missing("no Restart hook")
	} else {
		p = r.f.Restart()
	}

	var mu sync.Mutex
	asked := map[key]bool{}
	ctx, cancel := r.context()
	defer cancel()
	// Everything but the stale generation counts as running, so that the suite
	// removes nothing of anybody else.
	n, err := p.Sweep(ctx, func(id string, generation int64) bool {
		mu.Lock()
		defer mu.Unlock()
		asked[key{id, generation}] = true
		return id != stale.ID || generation != stale.Generation
	})
	if err != nil {
		r.violate("Sweep failed: %v", err)
		return
	}
	for _, l := range []*isolation.Launch{&stale, &running, &other} {
		if !asked[key{l.ID, l.Generation}] {
			r.violate("Sweep did not ask about every workload generation it found")
			break
		}
	}
	if n != 1 {
		r.violate("Sweep says it removed %d workload generations, want 1", n)
	}
	r.kept(spared, "Sweep")
	if now, ok := r.objects(); ok && len(owned(now, stale)) > 0 {
		r.violate("Sweep left objects of a workload that does not run")
	}
	if s, ok := r.state(running); ok && !s.Running {
		r.violate("Sweep stopped a running workload")
	}
}

func (r *run) target() {
	foreign := r.f.Foreign
	switch {
	case foreign == nil:
		r.missing("no Foreign image")
		return
	case foreign.Target.Arch == runtime.GOARCH:
		r.missing("the Foreign image has the architecture of this process")
		return
	}

	var mu sync.Mutex
	var opened []isolation.Target
	content := []byte("for " + foreign.Target.String())
	file := injection(content, content)
	open := file.Open
	file.Open = func(ctx context.Context, t isolation.Target) (isolation.Blob, error) {
		mu.Lock()
		opened = append(opened, t)
		mu.Unlock()
		return open(ctx, t)
	}

	l := r.launch("foreign", 1)
	l.Image = foreign.Image
	l.Inject = append(l.Inject, file)
	ctx, cancel := r.context()
	defer cancel()
	// A system that cannot run the image may fail to prepare it. What was
	// asked for is judged either way.
	in, err := r.f.Platform.Prepare(ctx, l)
	if err == nil && in != nil {
		r.cleanup(in)
	}

	mu.Lock()
	defer mu.Unlock()
	if len(opened) == 0 {
		r.violate("the injection was never opened (Prepare: %v)", err)
	}
	for _, t := range opened {
		if t != foreign.Target {
			r.violate("the injection was opened for %s, and the image is %s", t, foreign.Target)
		}
	}
}

// visible looks for a token in what the workload can see.
func (r *run) visible(l isolation.Launch) {
	if r.f.Visible == nil {
		r.missing("no Visible hook")
		return
	}
	texts, err := r.f.Visible(r.next(), l.ID, l.Generation)
	if err != nil {
		r.missing("Visible hook failed: " + err.Error())
		return
	}
	r.leak("what the workload can see", texts...)
}

// token looks for the gateway token everywhere. The platform of the fixture is
// watched, so what it returns needs no check here: it is enough to call it.
func (r *run) token() {
	r.tokenOfARun(r.launch("token", 1))
	r.tokenInFailures()
	r.tokenInChanges()
	r.tokenInBreaks()
	if r.f.NeedsToken {
		if !r.tokens.asked() {
			r.violate("Prepare never asked for the gateway token")
		}
		r.tokenRequired()
	}
}

// tokenOfARun follows one workload and looks everywhere on the way.
func (r *run) tokenOfARun(l isolation.Launch) {
	in, ok := r.prepare(r.f.Platform, l)
	if !ok {
		return
	}
	// A failure of these is another rule's to judge.
	_, _ = r.f.Platform.Capabilities(r.next())
	in.Report()
	// The platform got the map and the slices themselves.
	for name, value := range l.Env {
		r.leak("the environment of the launch", name, value)
	}
	r.leak("the command of the launch", slices.Concat(l.Command, l.Wrap)...)
	r.objects()
	r.visible(l)
	if !r.start(in) {
		return
	}
	in.Report()
	r.objects()
	r.visible(l)
	_ = in.Logs(r.next(), io.Discard, io.Discard)
	// The generation exists, and it runs.
	if again, err := r.f.Platform.Prepare(r.next(), l); err == nil && again != nil {
		r.cleanup(again)
	}
	_ = in.Start(r.next())
	r.close(in)

	// Validate gets no launch: by now the platform has had the token.
	_, _ = r.f.Platform.Validate(r.next(), l.Profile)
}

// tokenInFailures looks at the errors of failed steps. Whether the platform
// fails as it should is judged by failed-steps.
func (r *run) tokenInFailures() {
	l := r.launch("injection", 1)
	l.Inject = append(l.Inject, injection([]byte("content"), []byte("another")))
	if in, err := r.f.Platform.Prepare(r.next(), l); err == nil && in != nil {
		r.cleanup(in)
	}
	for i, f := range r.f.Failures {
		l := r.launch("error"+string(rune('a'+i%26)), int64(i+1))
		switch f.Operation {
		case OpValidate:
			// The platform has had the token of the run before.
			restore := f.Inject()
			_, _ = r.f.Platform.Validate(r.next(), l.Profile)
			restore()
		case OpPrepare:
			restore := f.Inject()
			in, err := r.f.Platform.Prepare(r.next(), l)
			restore()
			if err == nil && in != nil {
				r.cleanup(in)
			}
		case OpStart:
			if in, ok := r.prepare(r.f.Platform, l); ok {
				restore := f.Inject()
				_ = in.Start(r.next())
				restore()
				_ = in.Close(r.next())
			}
		}
	}
}

// tokenInChanges looks at the errors of a refused Start.
func (r *run) tokenInChanges() {
	for i, change := range r.f.Changes {
		l := r.launch("refused", int64(i+1))
		if in, ok := r.prepare(r.f.Platform, l); ok && change.Apply(r.next(), l) == nil {
			_ = in.Start(r.next())
			in.Report()
			_ = in.Close(r.next())
		}
	}
}

// tokenInBreaks looks at what a broken workload gives.
func (r *run) tokenInBreaks() {
	for i, change := range r.f.Breaks {
		l := r.launch("broken", int64(i+1))
		in, ok := r.prepare(r.f.Platform, l)
		if !ok || !r.start(in) {
			continue
		}
		if change.Apply(r.next(), l) == nil {
			_, _ = in.Wait(r.next())
			in.Report()
			_ = in.Logs(r.next(), io.Discard, io.Discard)
		}
		_ = in.Close(r.next())
		r.restore(l, change)
		if change.Unreachable {
			// What Close could not remove.
			_, _ = r.f.Platform.Sweep(r.next(), func(id string, generation int64) bool {
				return id != l.ID || generation != l.Generation
			})
		}
	}
}

var errNoToken = errors.New("isolationtest: no token")

// tokenRequired requires a platform that needs a token to refuse without one.
func (r *run) tokenRequired() {
	for _, c := range []struct {
		name  string
		token tokenSource
	}{
		{"without a GatewayToken", nil},
		{"with a GatewayToken that fails", func(context.Context) (string, time.Time, error) { return "", time.Time{}, errNoToken }},
	} {
		left := r.leftovers()
		l := r.launch("required", 1)
		l.GatewayToken = c.token
		ctx, cancel := r.context()
		in, err := r.f.Platform.Prepare(ctx, l)
		cancel()
		if err == nil {
			r.violate("Prepare succeeded %s", c.name)
			if in != nil {
				r.cleanup(in)
				r.close(in)
			}
		}
		left("Prepare " + c.name)
	}
}
