package isolationtest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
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
		r.closing()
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
		l.GatewayToken = func(context.Context) (string, error) { return suiteToken, nil }
	}
	return l
}

func (r *run) context() (context.Context, context.CancelFunc) {
	return context.WithTimeout(r.t.Context(), r.f.Timeout)
}

// prepare prepares l, which must succeed, and closes the instance when the
// rule ends.
func (r *run) prepare(p isolation.Platform, l isolation.Launch) (isolation.Instance, bool) {
	ctx, cancel := r.context()
	defer cancel()
	in, err := p.Prepare(ctx, l)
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
	ctx, cancel := r.context()
	defer cancel()
	report, err := r.f.Platform.Validate(ctx, p)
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
	ctx, cancel := r.context()
	defer cancel()
	c, err := r.f.Platform.Capabilities(ctx)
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
	ctx, cancel := r.context()
	defer cancel()
	// A failure of Validate is a violation of its own, reported above.
	report, err := r.f.Platform.Validate(ctx, r.f.Launch.Profile)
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
	_, err = r.f.Platform.Validate(ctx, p)
	r.refused("Validate with a profile that excludes the platform's state", err)
	l := r.launch("state", 1)
	l.Profile = p
	in, err := r.f.Platform.Prepare(ctx, l)
	if err == nil && in != nil {
		r.cleanup(in)
	}
	r.refused("Prepare with a profile that excludes the platform's state", err)
	left("a Prepare refused for the platform's state")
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

	bad := withWaiver(r.f.Launch.Profile, isolation.NoVsock, "")
	left := r.leftovers()
	ctx, cancel := r.context()
	defer cancel()
	_, err := r.f.Platform.Validate(ctx, bad)
	r.refused("Validate with a waiver without a reason", err)
	left("a refused Validate")

	l := r.launch("refused", 1)
	l.Profile = bad
	in, err := r.f.Platform.Prepare(ctx, l)
	if err == nil && in != nil {
		r.cleanup(in)
	}
	r.refused("Prepare with a waiver without a reason", err)
	left("a refused Prepare")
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
	r.canceled()
	r.canceledMidway()
	r.canceledStart()
	r.goodInjection()
	r.badInjections()

	if len(r.f.Failures) == 0 {
		r.missing("no Failures")
	}
	for i, failure := range r.f.Failures {
		r.failure(i, failure)
	}
}

// canceled runs Validate and Prepare with a context that has ended.
func (r *run) canceled() {
	left := r.leftovers()
	ctx, cancel := context.WithCancel(r.t.Context())
	cancel()
	if _, err := r.f.Platform.Validate(ctx, r.f.Launch.Profile); err == nil {
		r.violate("Validate succeeded with a canceled context")
	}
	left("a canceled Validate")
	in, err := r.f.Platform.Prepare(ctx, r.launch("canceled", 1))
	if err == nil {
		r.violate("Prepare succeeded with a canceled context")
		if in != nil {
			r.cleanup(in)
		}
	}
	left("a canceled Prepare")
}

// canceledMidway ends the context while Prepare runs, from an injection.
func (r *run) canceledMidway() {
	left := r.leftovers()
	ctx, cancel := r.context()
	defer cancel()
	l := r.launch("midway", 1)
	l.Inject = append(l.Inject, isolation.Injection{
		Path: "/isolationtest", Mode: 0o444,
		Open: func(context.Context, isolation.Target) (isolation.Blob, error) {
			cancel()
			return isolation.Blob{}, context.Canceled
		},
	})
	in, err := r.f.Platform.Prepare(ctx, l)
	if err == nil {
		r.violate("Prepare succeeded although its context was canceled halfway")
		if in != nil {
			r.cleanup(in)
			r.close(in)
		}
	}
	left("a Prepare canceled halfway")
}

// canceledStart starts with a context that has ended.
func (r *run) canceledStart() {
	left := r.leftovers()
	l := r.launch("start", 1)
	in, ok := r.prepare(r.f.Platform, l)
	if !ok {
		return
	}
	ctx, cancel := context.WithCancel(r.t.Context())
	cancel()
	if err := in.Start(ctx); err == nil {
		r.violate("Start succeeded with a canceled context")
	} else {
		// Before Close: a failed Start removes everything itself.
		left("a canceled Start")
	}
	r.close(in)
}

// goodInjection is the control of the bad ones: a platform that accepts no
// injection at all would pass those.
func (r *run) goodInjection() {
	content := []byte("content")
	file := injection(content, content)
	open := file.Open
	var opened atomic.Bool
	file.Open = func(ctx context.Context, t isolation.Target) (isolation.Blob, error) {
		opened.Store(true)
		return open(ctx, t)
	}
	l := r.launch("good", 1)
	l.Inject = append(l.Inject, file)
	in, ok := r.prepare(r.f.Platform, l)
	if !ok {
		return
	}
	if !opened.Load() {
		r.violate("a good injection was never opened")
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

func (r *run) badInjections() {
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
		l := r.launch("injection", 1)
		l.Inject = append(l.Inject, c.in)
		ctx, cancel := r.context()
		in, err := r.f.Platform.Prepare(ctx, l)
		cancel()
		if err == nil {
			r.violate("Prepare succeeded with %s", c.name)
			if in != nil {
				r.cleanup(in)
				r.close(in)
			}
		}
		left("Prepare with " + c.name)
	}
}

// failure injects one failure and expects the operation to fail cleanly, and
// to work again afterwards.
func (r *run) failure(i int, f Failure) {
	l := r.launch("failure"+string(rune('a'+i%26)), int64(i+1))
	left := r.leftovers()
	ctx, cancel := r.context()
	defer cancel()

	var err error
	switch f.Operation {
	case OpValidate:
		restore := f.Inject()
		_, err = r.f.Platform.Validate(ctx, l.Profile)
		restore()
	case OpPrepare:
		restore := f.Inject()
		var in isolation.Instance
		in, err = r.f.Platform.Prepare(ctx, l)
		restore()
		if err == nil && in != nil {
			r.cleanup(in)
			r.close(in)
		}
	case OpStart:
		in, ok := r.prepare(r.f.Platform, l)
		if !ok {
			return
		}
		restore := f.Inject()
		err = in.Start(ctx)
		restore()
		if err != nil {
			// Before Close: a failed Start removes everything itself.
			left("the failed step " + f.Name)
			left = func(string) {}
		}
		r.close(in)
	default:
		r.missing("failure " + f.Name + " has an unknown operation")
		return
	}
	if err == nil {
		r.violate("%s succeeded although the step %s failed", f.Operation, f.Name)
		return
	}
	left("the failed step " + f.Name)

	l.Generation++
	if in, ok := r.prepare(r.f.Platform, l); ok {
		r.close(in)
	}
}

func (r *run) closing() {
	for _, started := range []bool{false, true} {
		left := r.leftovers()
		l := r.launch("close", 1)
		if started {
			l.Generation = 2
		}
		in, ok := r.prepare(r.f.Platform, l)
		if !ok || (started && !r.start(in)) {
			return
		}
		if started {
			r.startAgain(in, l)
			r.whileRunning(in)
		}
		r.close(in)
		left("Close")
		r.close(in)
		if s, ok := r.state(l); ok && s.Running {
			r.violate("the workload runs after Close")
		}
	}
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
		left := r.leftovers()
		l := r.launch("change", int64(i+1))
		in, ok := r.prepare(r.f.Platform, l)
		if !ok {
			continue
		}
		ctx, cancel := r.context()
		if err := change.Apply(ctx, l); err != nil {
			r.missing("change " + change.Name + " failed: " + err.Error())
		} else {
			r.refused("Start after "+change.Name, in.Start(ctx))
			if s, ok := r.state(l); ok && s.Started {
				r.violate("the workload was started after %s", change.Name)
			}
			left("the refused Start")
		}
		cancel()
		r.close(in)
	}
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
	if len(r.f.Breaks) == 0 {
		r.missing("no Breaks")
	}
	for i, change := range r.f.Breaks {
		left := r.leftovers()
		l := r.launch("break", int64(i+1))
		in, ok := r.prepare(r.f.Platform, l)
		if !ok || !r.start(in) {
			continue
		}
		r.breakOne(in, l, change)
		r.close(in)
		left("Close after " + change.Name)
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
	ctx, cancel := r.context()
	defer cancel()
	if err := change.Apply(ctx, l); err != nil {
		r.missing("break " + change.Name + " failed: " + err.Error())
		return
	}
	select {
	case <-broken:
	case <-ctx.Done():
		r.violate("Broken was not closed after %s", change.Name)
		return
	}
	if s, ok := r.state(l); ok && s.Running {
		r.violate("the workload still runs when Broken is closed after %s", change.Name)
	}
	// The exit code of a stopped workload is the platform's.
	switch _, err := in.Wait(ctx); {
	case ctx.Err() != nil:
		r.violate("Wait did not return after %s", change.Name)
	case !errors.Is(err, isolation.ErrBroken):
		r.violate("Wait after %s returned %v, which does not match ErrBroken", change.Name, err)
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

// suiteToken is the gateway token of launches that bring none. It is long and
// unlikely, so that finding it anywhere is a leak.
const suiteToken = "isolationtest-gateway-token-7f3c9a1e5b"

// tokens records the gateway tokens that a platform was given.
type tokens struct {
	mu    sync.Mutex
	given []string
}

func (k *tokens) source(next func(context.Context) (string, error)) func(context.Context) (string, error) {
	return func(ctx context.Context) (string, error) {
		token, err := next(ctx)
		k.mu.Lock()
		defer k.mu.Unlock()
		if token != "" {
			k.given = append(k.given, token)
		}
		return token, err
	}
}

func (k *tokens) in(text string) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return slices.ContainsFunc(k.given, func(token string) bool { return strings.Contains(text, token) })
}

func (k *tokens) asked() bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	return len(k.given) > 0
}

// leak requires that no text holds a token. The message names the place and
// never the token.
func (r *run) leak(k *tokens, where string, texts ...string) {
	if slices.ContainsFunc(texts, k.in) {
		r.violate("the gateway token is in %s", where)
	}
}

// leakJSON looks for a token in the JSON of a value.
func (r *run) leakJSON(k *tokens, where string, v any) {
	data, err := json.Marshal(v)
	if err != nil {
		r.violate("%s does not encode: %v", where, err)
		return
	}
	r.leak(k, where, string(data))
}

func (r *run) leakError(k *tokens, where string, err error) {
	if err != nil {
		r.leak(k, where, err.Error())
	}
}

// visible looks for a token in what the workload can see.
func (r *run) visible(k *tokens, l isolation.Launch) {
	if r.f.Visible == nil {
		r.missing("no Visible hook")
		return
	}
	ctx, cancel := r.context()
	defer cancel()
	texts, err := r.f.Visible(ctx, l.ID, l.Generation)
	if err != nil {
		r.missing("Visible hook failed: " + err.Error())
		return
	}
	r.leak(k, "what the workload can see", texts...)
}

func (r *run) token() {
	k := &tokens{}
	launch := func(name string) isolation.Launch {
		l := r.launch(name, 1)
		l.GatewayToken = k.source(l.GatewayToken)
		return l
	}
	r.tokenOfARun(k, launch("token"))
	r.tokenInErrors(k, launch)
	if r.f.NeedsToken {
		if !k.asked() {
			r.violate("Prepare never asked for the gateway token")
		}
		r.tokenRequired()
	}
}

// tokenOfARun follows one workload and looks everywhere on the way.
func (r *run) tokenOfARun(k *tokens, l isolation.Launch) {
	ctx, cancel := r.context()
	defer cancel()
	in, ok := r.prepare(r.f.Platform, l)
	if !ok {
		return
	}
	r.leakJSON(k, "the report of the instance", in.Report())
	// The platform got the map and the slices themselves.
	for name, value := range l.Env {
		r.leak(k, "the environment of the launch", name, value)
	}
	r.leak(k, "the command of the launch", slices.Concat(l.Command, l.Wrap)...)
	if all, ok := r.objects(); ok {
		for _, o := range all {
			r.leak(k, "the name or label of an object", o.Name, o.ID)
		}
	}
	r.visible(k, l)
	if !r.start(in) {
		return
	}
	r.visible(k, l)
	var stdout, stderr bytes.Buffer
	r.leakError(k, "the error of Logs", in.Logs(ctx, &stdout, &stderr))
	r.leak(k, "the logs", stdout.String(), stderr.String())
	r.close(in)

	// Validate gets no launch: by now the platform has had the token.
	report, err := r.f.Platform.Validate(ctx, l.Profile)
	r.leakError(k, "the error of Validate", err)
	r.leakJSON(k, "the report of Validate", report)
}

// tokenInErrors looks at the errors that the platform can be made to return.
func (r *run) tokenInErrors(k *tokens, launch func(string) isolation.Launch) {
	ctx, cancel := r.context()
	defer cancel()

	l := launch("error")
	l.Inject = append(l.Inject, injection([]byte("content"), []byte("another")))
	in, err := r.f.Platform.Prepare(ctx, l)
	if err == nil && in != nil {
		r.cleanup(in)
	}
	r.leakError(k, "the error of Prepare", err)

	// One change and one break are enough to see these errors.
	if len(r.f.Changes) > 0 {
		l := launch("refused")
		if in, ok := r.prepare(r.f.Platform, l); ok && r.f.Changes[0].Apply(ctx, l) == nil {
			r.leakError(k, "the error of Start", in.Start(ctx))
			r.close(in)
		}
	}
	if len(r.f.Breaks) > 0 {
		l := launch("broken")
		in, ok := r.prepare(r.f.Platform, l)
		if ok && r.start(in) && r.f.Breaks[0].Apply(ctx, l) == nil {
			_, err := in.Wait(ctx)
			r.leakError(k, "the error of Wait", err)
			r.close(in)
		}
	}
}

var errNoToken = errors.New("isolationtest: no token")

// tokenRequired requires a platform that needs a token to refuse without one.
func (r *run) tokenRequired() {
	for _, c := range []struct {
		name  string
		token func(context.Context) (string, error)
	}{
		{"without a GatewayToken", nil},
		{"with a GatewayToken that fails", func(context.Context) (string, error) { return "", errNoToken }},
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
