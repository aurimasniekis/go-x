package isolationtest

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"runtime"
	"slices"
	"strings"
	"sync"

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
	}
}

// launch is the launch of the fixture under an ID of this rule.
func (r *run) launch(name string, generation int64) isolation.Launch {
	l := r.f.Launch
	l.ID = strings.TrimPrefix(l.ID+"-"+string(r.res.Rule)+"-"+name, "-")
	l.Generation = generation
	l.Inject = slices.Clone(l.Inject)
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
		r.close(in)
		left("Close")
		r.close(in)
		if s, ok := r.state(l); ok && s.Running {
			r.violate("the workload runs after Close")
		}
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
	// The exit code of a stopped workload is the platform's; only the return
	// matters.
	if _, err := in.Wait(ctx); err != nil && ctx.Err() != nil {
		r.violate("Wait did not return after %s", change.Name)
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

func (r *run) sweep() {
	running, stale := r.launch("running", 1), r.launch("stale", 1)
	keepRunning, ok := r.prepare(r.f.Platform, running)
	if !ok || !r.start(keepRunning) {
		return
	}
	if _, ok := r.prepare(r.f.Platform, stale); !ok {
		return
	}
	all, ok := r.objects()
	if !ok {
		return
	}
	spared, doomed := owned(all, running), owned(all, stale)
	if len(spared) == 0 || len(doomed) == 0 {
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
	asked := map[string]bool{}
	ctx, cancel := r.context()
	defer cancel()
	// Everything but the stale generation counts as running, so that the suite
	// removes nothing of anybody else.
	n, err := p.Sweep(ctx, func(id string, generation int64) bool {
		mu.Lock()
		defer mu.Unlock()
		asked[id] = true
		return id != stale.ID || generation != stale.Generation
	})
	if err != nil {
		r.violate("Sweep failed: %v", err)
		return
	}
	if !asked[stale.ID] || !asked[running.ID] {
		r.violate("Sweep did not ask about every workload it found")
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
