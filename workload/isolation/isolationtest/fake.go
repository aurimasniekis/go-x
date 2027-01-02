package isolationtest

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/netip"
	"runtime"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
)

// The images a [Fake] knows. FakeImage is for linux/amd64. FakeForeignImage is
// for linux/riscv64, or linux/arm64 in a process built for riscv64.
const (
	FakeImage        = "isolationtest.invalid/app:1"
	FakeForeignImage = "isolationtest.invalid/app:foreign"
)

// fakeKilled is the exit code of a workload that the fake stops itself.
const fakeKilled = 137

var (
	errFakeStep  = errors.New("isolationtest: injected failure")
	errFakeImage = errors.New("isolationtest: no such image")
	errFakeExist = errors.New("isolationtest: this generation exists")
	errFakeState = errors.New("isolationtest: the instance cannot start")
	errFakeFile  = errors.New("isolationtest: injection without content or with a bad mode")
	errFakeKeep  = errors.New("isolationtest: Sweep without keep")
	errNoRunning = errors.New("isolationtest: no such running workload")
	errFakeLost  = errors.New("isolationtest: the workload cannot be reached")
	errFakePorts = errors.New("isolationtest: an empty list of ports")
	errFakeNet   = errors.New("isolationtest: a launch without a network takes no ports, DNS, subnet or gateway token")
	errFakeEarly = errors.New("isolationtest: the workload was not started")
)

// Fake is an [isolation.Platform] in memory. It runs no process and isolates
// nothing, and its reports say that everything is enforced: use it only to
// test code that uses a Platform. It is safe for concurrent use.
//
// A Fake is also an [isolation.NoNetworkPlatform], and its instances are an
// [isolation.LogFollower]; [Fake.Basic] hides both. The output of a workload
// is what [Fake.Write] gave it.
//
// A workload of a Fake runs from Start until [Fake.Exit], [Fake.Break], Close
// or Sweep. While [Fake.Disconnect] cuts it off, Close and Sweep cannot stop
// it.
type Fake struct{ s *fakeSystem }

var (
	_ isolation.NoNetworkPlatform = (*Fake)(nil)
	_ isolation.LogFollower       = (*fakeInstance)(nil)
)

// fakeSystem is what restarted Fakes share.
type fakeSystem struct {
	mu      sync.Mutex
	objects map[string]Object
	live    map[fakeKey]*fakeInstance
	started map[fakeKey]bool
	failing map[string]bool
}

type fakeKey struct {
	id         string
	generation int64
}

// NewFake returns an empty Fake.
func NewFake() *Fake {
	return &Fake{s: &fakeSystem{
		objects: map[string]Object{},
		live:    map[fakeKey]*fakeInstance{},
		started: map[fakeKey]bool{},
		failing: map[string]bool{},
	}}
}

func foreignTarget() isolation.Target {
	if runtime.GOARCH == "riscv64" {
		return isolation.Target{OS: "linux", Arch: "arm64"}
	}
	return isolation.Target{OS: "linux", Arch: "riscv64"}
}

// The steps of the fake, by operation.
func fakeSteps() []struct {
	op    Operation
	names []string
} {
	return []struct {
		op    Operation
		names []string
	}{
		{OpValidate, []string{"validate.network", "validate.probe"}},
		{OpPrepare, []string{"prepare.network", "prepare.files", "prepare.holder", "prepare.probe"}},
		{OpStart, []string{"start.process"}},
	}
}

// Fixture describes the fake to [Run], with every hook.
func (f *Fake) Fixture() Fixture {
	var failures []Failure
	for _, step := range fakeSteps() {
		for _, name := range step.names {
			failures = append(failures, Failure{Name: name, Operation: step.op, Inject: func() func() {
				return f.Fail(name)
			}})
		}
	}
	return Fixture{
		Platform: f,
		Launch:   isolation.Launch{ID: "fake", Generation: 1, Image: FakeImage},
		Objects:  f.Objects,
		Workload: f.Workload,
		Failures: failures,
		Changes: []Change{{Name: "a second network", Apply: func(_ context.Context, l isolation.Launch) error {
			return f.Change(l.ID, l.Generation)
		}}},
		Breaks: []Change{
			{Name: "a second network", Apply: func(_ context.Context, l isolation.Launch) error {
				return f.Break(l.ID, l.Generation)
			}},
			{
				Name: "a lost connection", Unreachable: true,
				Apply: func(_ context.Context, l isolation.Launch) error {
					return f.Disconnect(l.ID, l.Generation)
				},
				Restore: func(_ context.Context, l isolation.Launch) error {
					f.Reconnect(l.ID, l.Generation)
					return nil
				},
			},
		},
		NoNetworkChanges: []Change{{Name: "a network attached", Apply: func(ctx context.Context, l isolation.Launch) error {
			return f.attach(ctx, l.ID, l.Generation)
		}}},
		WayOut: func(_ context.Context, l isolation.Launch) (bool, error) {
			return f.wayOut(l.ID, l.Generation)
		},
		Write: func(_ context.Context, l isolation.Launch, stdout, stderr string) error {
			return f.Write(l.ID, l.Generation, stdout, stderr)
		},
		Exit: func(_ context.Context, l isolation.Launch) error {
			return f.Exit(l.ID, l.Generation, 0)
		},
		Restart: func() isolation.Platform { return &Fake{s: f.s} },
		Visible: f.visible,
		Foreign: &Foreign{Image: FakeForeignImage, Target: foreignTarget()},
		Timeout: 5 * time.Second,
	}
}

// Fail makes a step fail until restore is called. The steps are
// "validate.network", "validate.probe", "prepare.network", "prepare.files",
// "prepare.holder", "prepare.probe" and "start.process".
func (f *Fake) Fail(step string) (restore func()) {
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	f.s.failing[step] = true
	return func() {
		f.s.mu.Lock()
		defer f.s.mu.Unlock()
		delete(f.s.failing, step)
	}
}

// Objects lists what the fake holds, ordered by name.
func (f *Fake) Objects(context.Context) ([]Object, error) {
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	all := make([]Object, 0, len(f.s.objects))
	for _, o := range f.s.objects {
		all = append(all, o)
	}
	slices.SortFunc(all, func(a, b Object) int {
		switch {
		case a.Name < b.Name:
			return -1
		case a.Name > b.Name:
			return 1
		}
		return 0
	})
	return all, nil
}

// visible returns what the process of a workload would see.
func (f *Fake) visible(_ context.Context, id string, generation int64) ([]string, error) {
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	in := f.s.live[fakeKey{id, generation}]
	if in == nil {
		return nil, fmt.Errorf("%w: %s generation %d", errNoRunning, id, generation)
	}
	return slices.Clone(in.seen), nil
}

// wayOut says whether a workload generation has the network object.
func (f *Fake) wayOut(id string, generation int64) (bool, error) {
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	if f.s.live[fakeKey{id, generation}] == nil {
		return false, fmt.Errorf("%w: %s generation %d", errNoRunning, id, generation)
	}
	_, ok := f.s.objects[fmt.Sprintf("network-%s-%d", id, generation)]
	return ok, nil
}

// Workload says whether a workload generation was started and whether it runs.
func (f *Fake) Workload(_ context.Context, id string, generation int64) (State, error) {
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	k := fakeKey{id, generation}
	in := f.s.live[k]
	return State{Started: f.s.started[k], Running: in != nil && in.running}, nil
}

// running returns the instance of a running workload. The lock is held.
func (f *Fake) running(k fakeKey) (*fakeInstance, error) {
	if in := f.s.live[k]; in != nil && in.running {
		return in, nil
	}
	return nil, fmt.Errorf("%w: %s generation %d", errNoRunning, k.id, k.generation)
}

// Exit ends a running workload with an exit code.
func (f *Fake) Exit(id string, generation int64, code int) error {
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	in, err := f.running(fakeKey{id, generation})
	if err != nil {
		return err
	}
	in.stop(code)
	return nil
}

// Write adds stdout and stderr to the output of a running workload, as its
// process would.
func (f *Fake) Write(id string, generation int64, stdout, stderr string) error {
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	in, err := f.running(fakeKey{id, generation})
	if err != nil {
		return err
	}
	in.stdout = append(in.stdout, stdout...)
	in.stderr = append(in.stderr, stderr...)
	close(in.more)
	in.more = make(chan struct{})
	return nil
}

// attach is Break for a running workload and Change for a prepared one.
func (f *Fake) attach(ctx context.Context, id string, generation int64) error {
	if s, _ := f.Workload(ctx, id, generation); s.Running {
		return f.Break(id, generation)
	}
	return f.Change(id, generation)
}

// Basic returns the fake as a platform from before the optional interfaces: it
// is no [isolation.NoNetworkPlatform] and its instances are no
// [isolation.LogFollower]. It holds the same workloads as f, so the methods of
// f work on them. It is for testing code that must do without those
// interfaces, as with a wrapper that hides them.
func (f *Fake) Basic() isolation.Platform { return basicFake{f} }

// basicFake hides every method of a Fake that [isolation.Platform] has not.
type basicFake struct{ isolation.Platform }

// Prepare implements [isolation.Platform].
func (b basicFake) Prepare(ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
	in, err := b.Platform.Prepare(ctx, l)
	if err != nil {
		return nil, err
	}
	return struct{ isolation.Instance }{in}, nil
}

// Change alters a prepared workload so that its Start refuses.
func (f *Fake) Change(id string, generation int64) error {
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	in := f.s.live[fakeKey{id, generation}]
	if in == nil {
		return fmt.Errorf("%w: %s generation %d", errNoRunning, id, generation)
	}
	in.changed = true
	return nil
}

// Break makes a guarantee of a running workload stop holding: the fake stops
// the workload and closes Broken.
func (f *Fake) Break(id string, generation int64) error {
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	in, err := f.running(fakeKey{id, generation})
	if err != nil {
		return err
	}
	if in.reason != nil {
		return errFakeState
	}
	in.reason = fmt.Errorf("%w: a second network was attached", isolation.ErrBroken)
	in.stop(fakeKilled)
	close(in.broken)
	return nil
}

// Disconnect cuts the fake off from a running workload, as when an engine can
// no longer be reached: Broken closes, Wait returns an error that matches
// [isolation.ErrBroken] and [isolation.ErrStopUnconfirmed], and the workload
// runs on until [Fake.Reconnect] and then Close or Sweep.
func (f *Fake) Disconnect(id string, generation int64) error {
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	in, err := f.running(fakeKey{id, generation})
	if err != nil {
		return err
	}
	if in.reason != nil {
		return errFakeState
	}
	in.lost = true
	in.reason = fmt.Errorf("%w: %w: the connection was lost", isolation.ErrBroken, isolation.ErrStopUnconfirmed)
	in.stopped, in.code = true, -1
	close(in.done)
	close(in.broken)
	return nil
}

// Reconnect undoes [Fake.Disconnect]. For a workload that is not cut off it
// does nothing.
func (f *Fake) Reconnect(id string, generation int64) {
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	if in := f.s.live[fakeKey{id, generation}]; in != nil {
		in.lost = false
	}
}

// Capabilities implements [isolation.Platform].
func (f *Fake) Capabilities(ctx context.Context) (isolation.Capabilities, error) {
	if err := ctx.Err(); err != nil {
		return isolation.Capabilities{}, fmt.Errorf("isolationtest: %w", err)
	}
	return isolation.Capabilities{Platform: "isolationtest fake", Support: isolation.Unverified}, nil
}

func (f *Fake) report(p isolation.Profile, noNetwork bool) isolation.Report {
	r := isolation.Report{
		Platform: "isolationtest fake", Support: isolation.Unverified, At: time.Now().UTC(),
		NoNetwork: noNetwork,
	}
	for _, g := range isolation.Guarantees() {
		if noNetwork && (g == isolation.GatewayReachable || g == isolation.ArrivalIdentity || g == isolation.NoRouting) {
			continue
		}
		var probes []string
		if kind, ok := neededProbe(g); ok {
			probes = []string{string(kind)}
		}
		r.Findings = append(r.Findings, isolation.Finding{
			Guarantee: g,
			Level:     isolation.Enforced,
			Evidence:  []isolation.Evidence{isolation.ByConfig, isolation.ByProbe},
			Detail:    "fake: nothing is isolated",
			Probes:    probes,
		})
	}
	return r.WithWaivers(p)
}

// step creates an object, unless the step is made to fail or owner, the
// instance it is for, has been swept away.
func (f *Fake) step(ctx context.Context, name string, o Object, owner *fakeInstance) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("isolationtest: %s: %w", name, err)
	}
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	if f.s.failing[name] {
		return fmt.Errorf("%w: %s", errFakeStep, name)
	}
	if owner != nil && f.s.live[owner.key] != owner {
		return fmt.Errorf("%w: swept while being prepared", errFakeState)
	}
	if o.Name != "" {
		f.s.objects[o.Name] = o
	}
	return nil
}

func (f *Fake) remove(names []string) {
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	for _, n := range names {
		delete(f.s.objects, n)
	}
}

// Validate implements [isolation.Platform].
func (f *Fake) Validate(ctx context.Context, p isolation.Profile) (isolation.Report, error) {
	const network = "validate-network"
	defer f.remove([]string{network})
	if err := f.step(ctx, "validate.network", Object{Name: network}, nil); err != nil {
		return isolation.Report{}, err
	}
	if err := f.step(ctx, "validate.probe", Object{}, nil); err != nil {
		return isolation.Report{}, err
	}
	return f.judged(p, false)
}

// ValidateNoNetwork implements [isolation.NoNetworkPlatform].
func (f *Fake) ValidateNoNetwork(ctx context.Context, p isolation.Profile) (isolation.Report, error) {
	if err := f.step(ctx, "validate.probe", Object{}, nil); err != nil {
		return isolation.Report{}, err
	}
	return f.judged(p, true)
}

// judged is the report of a validation, with its refusal.
func (f *Fake) judged(p isolation.Profile, noNetwork bool) (isolation.Report, error) {
	r := f.report(p, noNetwork)
	if err := r.Check(p); err != nil {
		return r, fmt.Errorf("isolationtest: validate: %w", err)
	}
	return r, nil
}

// fakeTarget is the platform of an image.
func fakeTarget(image string) (isolation.Target, error) {
	switch image {
	case FakeImage:
		return isolation.Target{OS: "linux", Arch: "amd64"}, nil
	case FakeForeignImage:
		return foreignTarget(), nil
	}
	return isolation.Target{}, fmt.Errorf("%w: %s", errFakeImage, image)
}

// Prepare implements [isolation.Platform].
func (f *Fake) Prepare(ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
	if l.Ports != nil && len(l.Ports) == 0 {
		return nil, errFakePorts
	}
	return f.prepare(ctx, l, false)
}

// PrepareNoNetwork implements [isolation.NoNetworkPlatform].
func (f *Fake) PrepareNoNetwork(ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
	if l.Ports != nil || l.DNS || l.Subnet != (netip.Prefix{}) || l.GatewayToken != nil {
		return nil, errFakeNet
	}
	return f.prepare(ctx, l, true)
}

func (f *Fake) prepare(ctx context.Context, l isolation.Launch, noNetwork bool) (isolation.Instance, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("isolationtest: prepare: %w", err)
	}
	report := f.report(l.Profile, noNetwork)
	if err := report.Check(l.Profile); err != nil {
		return nil, fmt.Errorf("isolationtest: prepare: %w", err)
	}
	target, err := fakeTarget(l.Image)
	if err != nil {
		return nil, err
	}

	key := fakeKey{l.ID, l.Generation}
	in := &fakeInstance{
		f: f, key: key, report: report,
		done: make(chan struct{}), broken: make(chan struct{}), more: make(chan struct{}),
	}
	f.s.mu.Lock()
	if f.s.live[key] != nil {
		f.s.mu.Unlock()
		return nil, fmt.Errorf("%w: %s generation %d", errFakeExist, l.ID, l.Generation)
	}
	f.s.live[key] = in
	f.s.mu.Unlock()

	if err := in.build(ctx, l, target); err != nil {
		f.s.mu.Lock()
		defer f.s.mu.Unlock()
		// A Sweep removes an instance with all its objects; the names may
		// belong to a newer one by now.
		if f.s.live[key] == in {
			for _, n := range in.names {
				delete(f.s.objects, n)
			}
			delete(f.s.live, key)
		}
		return nil, err
	}
	return in, nil
}

// build creates the objects of an instance.
func (in *fakeInstance) build(ctx context.Context, l isolation.Launch, target isolation.Target) error {
	// The fake has no relay. It asks for the token as a platform would and
	// keeps it from the workload.
	if l.GatewayToken != nil {
		if _, _, err := l.GatewayToken(ctx); err != nil {
			return fmt.Errorf("isolationtest: gateway token: %w", err)
		}
	}
	for name, value := range l.Env {
		in.see(name + "=" + value)
	}
	in.see(slices.Concat(l.Command, l.Wrap)...)
	kinds := []string{"network", "files", "holder", "probe"}
	if in.report.NoNetwork {
		kinds = kinds[1:]
	}
	for _, kind := range kinds {
		o := Object{Name: fmt.Sprintf("%s-%s-%d", kind, l.ID, l.Generation), ID: l.ID, Generation: l.Generation}
		if kind == "probe" {
			o.Name = "" // the probe leaves no object
		}
		if err := in.f.step(ctx, "prepare."+kind, o, in); err != nil {
			return err
		}
		if o.Name != "" {
			in.names = append(in.names, o.Name)
		}
		if kind == "files" {
			if err := in.inject(ctx, l.Inject, target); err != nil {
				return err
			}
		}
	}
	return nil
}

func (in *fakeInstance) inject(ctx context.Context, files []isolation.Injection, target isolation.Target) error {
	for _, file := range files {
		if file.Open == nil || file.Mode&^fs.ModePerm != 0 {
			return fmt.Errorf("%w: %q", errFakeFile, file.Path)
		}
		blob, err := file.Open(ctx, target)
		if err != nil {
			return fmt.Errorf("isolationtest: injection %q: %w", file.Path, err)
		}
		var content strings.Builder
		if err := blob.Transfer(&content); err != nil {
			return fmt.Errorf("isolationtest: injection %q: %w", file.Path, err)
		}
		in.see(file.Path, content.String())
	}
	return nil
}

// see records what the workload can see.
func (in *fakeInstance) see(texts ...string) {
	in.f.s.mu.Lock()
	defer in.f.s.mu.Unlock()
	in.seen = append(in.seen, texts...)
}

// Sweep implements [isolation.Platform].
func (f *Fake) Sweep(ctx context.Context, keep func(id string, generation int64) bool) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, fmt.Errorf("isolationtest: sweep: %w", err)
	}
	if keep == nil {
		return 0, errFakeKeep
	}
	found := map[fakeKey]bool{}
	f.s.mu.Lock()
	for _, o := range f.s.objects {
		found[fakeKey{o.ID, o.Generation}] = true
	}
	f.s.mu.Unlock()

	removed := 0
	var failed []error
	for k := range found {
		// Objects without an ID are left over from a validation. keep is
		// called without the lock: it may call the fake.
		if k.id != "" && keep(k.id, k.generation) {
			continue
		}
		if err := f.sweepOne(k); err != nil {
			failed = append(failed, err)
		} else if k.id != "" {
			removed++
		}
	}
	return removed, errors.Join(failed...)
}

// sweepOne removes one workload generation. Its objects are collected and
// removed under one lock, with those that appeared since Sweep listed them.
func (f *Fake) sweepOne(k fakeKey) error {
	f.s.mu.Lock()
	defer f.s.mu.Unlock()
	if in := f.s.live[k]; in != nil {
		if in.lost {
			return fmt.Errorf("%w: %s generation %d", errFakeLost, k.id, k.generation)
		}
		in.stop(fakeKilled)
		delete(f.s.live, k)
	}
	maps.DeleteFunc(f.s.objects, func(_ string, o Object) bool {
		return fakeKey{o.ID, o.Generation} == k
	})
	return nil
}

// fakeInstance is a prepared workload of a Fake. Everything that changes is
// guarded by the lock of the system.
type fakeInstance struct {
	f      *Fake
	key    fakeKey
	report isolation.Report
	names  []string
	seen   []string // what the workload would see

	stdout, stderr []byte        // what the workload wrote
	more           chan struct{} // closed and replaced when it writes

	running bool
	ran     bool // Start succeeded once
	stopped bool // done is closed
	changed bool
	lost    bool // cut off: it cannot be stopped or removed
	code    int
	reason  error // why the workload was stopped, if it broke
	done    chan struct{}
	broken  chan struct{}
}

// stop ends the workload, once. The lock is held.
func (in *fakeInstance) stop(code int) {
	in.running = false
	if !in.stopped {
		in.stopped, in.code = true, code
		close(in.done)
	}
}

// Report implements [isolation.Instance].
func (in *fakeInstance) Report() isolation.Report {
	r := in.report
	r.Findings = slices.Clone(r.Findings)
	r.Waivers = slices.Clone(r.Waivers)
	return r
}

// Start implements [isolation.Instance].
func (in *fakeInstance) Start(ctx context.Context) error {
	err := in.start(ctx)
	if err != nil && !errors.Is(err, errFakeState) {
		// A failed start of a prepared workload is never cut off.
		_ = in.discard()
	}
	return err
}

func (in *fakeInstance) start(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("isolationtest: start: %w", err)
	}
	s := in.f.s
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.live[in.key] != in || in.running || in.stopped:
		return errFakeState
	case in.changed:
		return &isolation.RefusedError{Platform: in.report.Platform, Problems: []isolation.Problem{{
			Guarantee: isolation.FixedNetwork,
			Reason:    "a second network was attached",
			Remedy:    "prepare the workload again",
		}}}
	case s.failing["start.process"]:
		return fmt.Errorf("%w: start.process", errFakeStep)
	}
	in.running, in.ran = true, true
	s.started[in.key] = true
	return nil
}

// discard removes the instance and its objects.
func (in *fakeInstance) discard() error {
	s := in.f.s
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.live[in.key] != in {
		return nil
	}
	if in.lost {
		return fmt.Errorf("%w: %s generation %d", errFakeLost, in.key.id, in.key.generation)
	}
	in.stop(fakeKilled)
	delete(s.live, in.key)
	for _, n := range in.names {
		delete(s.objects, n)
	}
	return nil
}

// Wait implements [isolation.Instance].
func (in *fakeInstance) Wait(ctx context.Context) (int, error) {
	select {
	case <-in.done:
	case <-ctx.Done():
		return 0, fmt.Errorf("isolationtest: wait: %w", ctx.Err())
	}
	in.f.s.mu.Lock()
	defer in.f.s.mu.Unlock()
	return in.code, in.reason
}

// Broken implements [isolation.Instance].
func (in *fakeInstance) Broken() <-chan struct{} { return in.broken }

// Logs implements [isolation.Instance]: it writes what [Fake.Write] gave.
func (in *fakeInstance) Logs(ctx context.Context, stdout, stderr io.Writer) error {
	if err := ctx.Err(); err != nil {
		return fmt.Errorf("isolationtest: logs: %w", err)
	}
	in.f.s.mu.Lock()
	out, errOut := slices.Clone(in.stdout), slices.Clone(in.stderr)
	in.f.s.mu.Unlock()
	return writeOutput(stdout, out, stderr, errOut)
}

// FollowLogs implements [isolation.LogFollower].
func (in *fakeInstance) FollowLogs(ctx context.Context, stdout, stderr io.Writer) error {
	var seenOut, seenErr int
	for {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("isolationtest: follow logs: %w", err)
		}
		in.f.s.mu.Lock()
		ran, lost, stopped, more := in.ran, in.lost, in.stopped, in.more
		out, errOut := slices.Clone(in.stdout[seenOut:]), slices.Clone(in.stderr[seenErr:])
		in.f.s.mu.Unlock()
		switch {
		case !ran:
			return errFakeEarly
		case lost:
			return errFakeLost
		}
		if err := writeOutput(stdout, out, stderr, errOut); err != nil {
			return err
		}
		seenOut, seenErr = seenOut+len(out), seenErr+len(errOut)
		if stopped {
			return nil
		}
		select {
		case <-more:
		case <-in.done:
		case <-ctx.Done():
		}
	}
}

// writeOutput writes what there is of each stream.
func writeOutput(stdout io.Writer, out []byte, stderr io.Writer, errOut []byte) error {
	for _, s := range []struct {
		to   io.Writer
		data []byte
	}{{stdout, out}, {stderr, errOut}} {
		if len(s.data) == 0 {
			continue
		}
		if _, err := s.to.Write(s.data); err != nil {
			return fmt.Errorf("isolationtest: logs: %w", err)
		}
	}
	return nil
}

// Close implements [isolation.Instance]. It removes everything also when its
// context has ended: nothing in memory blocks.
func (in *fakeInstance) Close(context.Context) error {
	return in.discard()
}
