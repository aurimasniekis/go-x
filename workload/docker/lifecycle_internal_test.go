package docker

import (
	"context"
	"errors"
	"io"
	"maps"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/isolation"
)

func keepNothing(string, int64) bool { return false }

func wantLeft(t *testing.T, f *fakeEngine, want []string) {
	t.Helper()
	if got := f.left(); !slices.Equal(got, want) {
		t.Errorf("left = %v, want %v", got, want)
	}
}

// A workload image carries labels of the platform: the platform sets all of
// them itself, so the workload is not taken for a validation.
func TestImageLabels(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.changeImage(workImage, func(img *imageInspect) {
		img.Config.Labels = map[string]string{labelRun: "x", labelOwner: "other", labelID: "other", labelInstance: "x"}
	})
	p := f.platform(t)
	in := prepare(t, p, testLaunch("a"))
	if err := in.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	before := f.left()
	n, err := p.Sweep(t.Context(), func(string, int64) bool { return true })
	if err != nil || n != 0 {
		t.Errorf("Sweep = %d, %v", n, err)
	}
	wantLeft(t, f, before)
}

// Somebody else's objects with the labels of the platform are left, because
// their names are not those that the labels give.
func TestForeignLabels(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	p := f.platform(t)
	labels := p.objects(workload{id: "a", generation: 1}).labels
	complete := p.base(workload{id: "a", generation: 1}) + "-workload"
	f.locked(func() {
		f.containers["x"] = &fakeContainer{
			id: "x", name: "database", spec: containerCreate{Labels: labels},
			networks: map[string]string{}, status: "running", done: make(chan struct{}),
		}
		f.containers["y"] = &fakeContainer{
			id: "y", name: complete + "-of-somebody", spec: containerCreate{Labels: labels},
			networks: map[string]string{}, status: "running", done: make(chan struct{}),
		}
		// The right name, without the label of a Prepare.
		partial := maps.Clone(labels)
		delete(partial, labelInstance)
		f.containers["z"] = &fakeContainer{
			id: "z", name: complete, spec: containerCreate{Labels: partial},
			networks: map[string]string{}, status: "running", done: make(chan struct{}),
		}
		f.volumes["data"] = &fakeVolume{labels: labels}
	})
	before := f.left()
	n, err := p.Sweep(t.Context(), keepNothing)
	if err != nil || n != 0 {
		t.Errorf("Sweep = %d, %v", n, err)
	}
	wantLeft(t, f, before)
}

// Two processes prepare the same generation, and the second one does not see
// the first one's objects in time. Whatever makes it fail, it removes only
// what it made itself.
func TestPrepareRace(t *testing.T) {
	t.Parallel()
	tests := map[string]func(*testing.T, *fakeEngine){
		"the network exists": func(*testing.T, *fakeEngine) {},
		"another error": func(t *testing.T, f *fakeEngine) {
			t.Helper()
			t.Cleanup(f.failOn("POST /networks/create"))
		},
		"only volumes are left to see": func(_ *testing.T, f *fakeEngine) {
			f.locked(func() {
				clear(f.containers)
				maps.DeleteFunc(f.networks, func(name string, _ *fakeNetwork) bool { return name != "bridge" })
			})
		},
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			prepare(t, f.platform(t), testLaunch("a"))
			second := f.platform(t)
			if _, err := second.Validate(t.Context(), allowed()); err != nil {
				t.Fatal(err)
			}
			change(t, f)
			before := f.left()
			var files string
			f.locked(func() { files = f.volumeFiles() })
			// The second one looks before the first one has created.
			var hidden atomic.Bool
			var saved map[string]map[string]string
			f.locked(func() {
				f.gate = func(call string) {
					switch {
					case call == "GET /containers/json" && hidden.CompareAndSwap(false, true):
						f.locked(func() { saved = f.hideLabels() })
					case strings.HasPrefix(call, "POST /networks/create"):
						f.locked(func() { f.showLabels(saved) })
					}
				}
			})
			// Another token, so that a write would show.
			l := testLaunch("a")
			l.GatewayToken = staticToken("second-token")
			if _, err := second.Prepare(t.Context(), l); err == nil {
				t.Fatal("prepared")
			}
			if !hidden.Load() {
				t.Fatal("the objects were not hidden")
			}
			wantLeft(t, f, before)
			f.locked(func() {
				if got := f.volumeFiles(); got != files {
					t.Errorf("the volumes of the first one were written: %s, want %s", got, files)
				}
			})
		})
	}
}

// volumeFiles are the files in the volumes.
func (f *fakeEngine) volumeFiles() string {
	var all []string
	for name, v := range f.volumes {
		for file, content := range v.files {
			all = append(all, name+"/"+file+"="+string(content))
		}
	}
	slices.Sort(all)
	return strings.Join(all, " ")
}

// hideLabels makes the objects invisible to lists until showLabels.
func (f *fakeEngine) hideLabels() map[string]map[string]string {
	saved := map[string]map[string]string{}
	for id, c := range f.containers {
		saved["c"+id], c.spec.Labels = c.spec.Labels, nil
	}
	for name, n := range f.networks {
		saved["n"+name], n.spec.Labels = n.spec.Labels, nil
	}
	hidden := map[string]*fakeVolume{}
	for name, v := range f.volumes {
		saved["v"+name], hidden[name] = v.labels, v
		v.labels = nil
	}
	return saved
}

// showLabels gives the labels back.
func (f *fakeEngine) showLabels(saved map[string]map[string]string) {
	for id, c := range f.containers {
		if l, ok := saved["c"+id]; ok {
			c.spec.Labels = l
		}
	}
	for name, n := range f.networks {
		if l, ok := saved["n"+name]; ok {
			n.spec.Labels = l
		}
	}
	for name, v := range f.volumes {
		if l, ok := saved["v"+name]; ok {
			v.labels = l
		}
	}
}

// A's objects are swept and B prepares the same generation: A's Close leaves
// B's objects.
func TestCloseAfterSweep(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	a := prepare(t, f.platform(t), testLaunch("a"))
	other := f.platform(t)
	if _, err := other.Sweep(t.Context(), keepNothing); err != nil {
		t.Fatal(err)
	}
	prepare(t, other, testLaunch("a"))
	before := f.left()
	if err := a.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	wantLeft(t, f, before)
}

// What is left of a generation, here one volume, refuses a Prepare before it
// creates anything.
func TestPrepareFindsLeftovers(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	p := f.platform(t)
	if _, err := p.Validate(t.Context(), allowed()); err != nil {
		t.Fatal(err)
	}
	set := p.objects(workload{id: "a", generation: 1})
	f.locked(func() { f.volumes[set.name("files")] = &fakeVolume{labels: set.labels} })
	before := f.left()
	var created atomic.Int32
	f.locked(func() {
		f.gate = func(call string) {
			if strings.HasPrefix(call, "POST ") {
				created.Add(1)
			}
		}
	})
	if _, err := p.Prepare(t.Context(), testLaunch("a")); !errors.Is(err, ErrExists) {
		t.Errorf("error = %v", err)
	}
	if n := created.Load(); n != 0 {
		t.Errorf("%d requests that create", n)
	}
	wantLeft(t, f, before)
}

// A Sweep leaves the objects of a validation that runs in the same Platform.
func TestSweepDuringValidation(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	p := f.platform(t)
	reached, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	f.locked(func() {
		f.gate = func(call string) {
			if strings.HasSuffix(call, "/wait") {
				once.Do(func() {
					close(reached)
					<-release
				})
			}
		}
	})
	done := make(chan error, 1)
	go func() {
		_, err := p.Validate(t.Context(), allowed())
		done <- err
	}()
	<-reached
	before := f.left()
	if _, err := p.Sweep(t.Context(), keepNothing); err != nil {
		t.Error(err)
	}
	wantLeft(t, f, before)
	if len(before) == 0 {
		t.Error("the validation has no objects")
	}
	close(release)
	if err := <-done; err != nil {
		t.Error(err)
	}
}

// within fails the test when call does not return in time.
func within(t *testing.T, what string, call func()) {
	t.Helper()
	done := make(chan struct{})
	go func() {
		defer close(done)
		call()
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatalf("%s did not return", what)
	}
}

// A token source that ignores its context holds nothing up.
func TestCloseWhileTheTokenSourceBlocks(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	c := clock.NewFake(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC))
	release := make(chan struct{})
	defer close(release)
	var calls atomic.Int32
	l := testLaunch("a")
	l.GatewayToken = func(context.Context) (string, time.Time, error) {
		if calls.Add(1) > 1 {
			<-release
		}
		return goodToken, c.Now().Add(time.Minute), nil
	}
	in := prepare(t, f.platform(t, WithClock(c), WithCheckInterval(24*time.Hour)), l)
	for calls.Load() < 2 {
		c.Advance(5 * time.Second)
		<-time.After(time.Millisecond)
	}
	within(t, "Close", func() {
		if err := in.Close(t.Context()); err != nil {
			t.Error(err)
		}
	})
	wantNothingLeft(t, f)
}

type body struct {
	read func([]byte) (int, error)
}

func (b body) Read(p []byte) (int, error) { return b.read(p) }
func (body) Close() error                 { return nil }

// Code of the caller that blocks, panics or ends its goroutine is an error of
// Prepare, which removes everything and lets the generation be used again.
func TestCallerCode(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	opening := func(open func() (io.ReadCloser, error)) func(*isolation.Launch) {
		return func(l *isolation.Launch) {
			good := fileInjection("/a", "a", false)
			l.Inject = []isolation.Injection{{
				Path: "/a", Mode: 0o444,
				Open: func(ctx context.Context, t isolation.Target) (isolation.Blob, error) {
					blob, err := good.Open(ctx, t)
					if err != nil {
						return blob, err
					}
					blob.Body, err = open()
					return blob, err
				},
			}}
		}
	}
	reading := func(read func([]byte) (int, error)) func(*isolation.Launch) {
		return opening(func() (io.ReadCloser, error) { return body{read}, nil })
	}
	block := func() { <-release }
	tests := map[string]func(*isolation.Launch){
		"open blocks": opening(func() (io.ReadCloser, error) { block(); return nil, errors.New("released") }),
		"open panics": opening(func() (io.ReadCloser, error) { panic("open") }),
		"open ends":   opening(func() (io.ReadCloser, error) { runtime.Goexit(); return nil, errors.New("unreached") }),
		"body blocks": reading(func([]byte) (int, error) { block(); return 0, io.EOF }),
		"body panics": reading(func([]byte) (int, error) { panic("read") }),
		"body ends":   reading(func([]byte) (int, error) { runtime.Goexit(); return 0, nil }),
		"token blocks": func(l *isolation.Launch) {
			l.GatewayToken = func(context.Context) (string, time.Time, error) { block(); return "", time.Time{}, nil }
		},
		"token panics": func(l *isolation.Launch) {
			l.GatewayToken = func(context.Context) (string, time.Time, error) { panic("token") }
		},
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			p := f.platform(t, WithCallTimeout(500*time.Millisecond))
			l := testLaunch("a")
			change(&l)
			within(t, "Prepare", func() {
				if _, err := p.Prepare(t.Context(), l); err == nil {
					t.Error("prepared")
				}
			})
			wantNothingLeft(t, f)
			prepare(t, p, testLaunch("a"))
		})
	}
}

// A context that ends while a body blocks ends Prepare.
func TestPrepareContextDuringInjection(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	p := f.platform(t)
	ctx, cancel := context.WithCancel(t.Context())
	release := make(chan struct{})
	defer close(release)
	l := testLaunch("a")
	l.Inject = []isolation.Injection{{
		Path: "/a", Mode: 0o444,
		Open: func(context.Context, isolation.Target) (isolation.Blob, error) {
			return isolation.Blob{Size: 1, Body: body{func([]byte) (int, error) {
				cancel()
				<-release
				return 0, io.EOF
			}}}, nil
		},
	}}
	within(t, "Prepare", func() {
		if _, err := p.Prepare(ctx, l); !errors.Is(err, context.Canceled) {
			t.Errorf("error = %v", err)
		}
	})
	wantNothingLeft(t, f)
}

type stuckBinaries struct{ release chan struct{} }

func (s stuckBinaries) Resolve(ctx context.Context, t bootstrap.Target) (bootstrap.Artifact, error) {
	<-s.release
	return binaries{}.Resolve(ctx, t)
}

func TestBinaryProviderBlocks(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	stuck := stuckBinaries{make(chan struct{})}
	defer close(stuck.release)
	p, err := New(Engine{URL: f.server.URL, Client: f.server.Client()}, testGateway(), stuck,
		WithCallTimeout(200*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	within(t, "Validate", func() {
		if _, err := p.Validate(t.Context(), allowed()); !errors.Is(err, context.DeadlineExceeded) {
			t.Errorf("error = %v", err)
		}
	})
}

// advance moves a fake clock until the condition holds.
func advance(t *testing.T, c *clock.Fake, condition func() bool) {
	t.Helper()
	for range 4000 {
		if condition() {
			return
		}
		c.Advance(5 * time.Second)
		<-time.After(time.Millisecond)
	}
	t.Fatal("the condition does not hold")
}

// A workload that cannot be stopped is reported as such, and the platform goes
// on trying until it stops, also after a Close that failed.
func TestStopGoesOn(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	c := clock.NewFake(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC))
	in := prepare(t, f.platform(t, WithClock(c), WithCheckInterval(24*time.Hour)), testLaunch("a"))
	if err := in.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	restore := f.failOn("/containers/")
	f.endStreams()
	var waited atomic.Bool
	var err error
	go func() {
		_, err = in.Wait(context.Background())
		waited.Store(true)
	}()
	advance(t, c, waited.Load)
	if !errors.Is(err, isolation.ErrStopUnconfirmed) {
		t.Errorf("Wait = %v", err)
	}
	if err := in.Close(t.Context()); err == nil {
		t.Fatal("Close succeeded while the engine fails")
	}
	restore()
	advance(t, c, func() (stopped bool) {
		f.locked(func() { stopped = f.role("workload", "a", 1).status == "exited" })
		return stopped
	})
}

// Close removes first: it does not wait for the attempts to stop a broken
// workload with an engine that does not answer them.
func TestCloseDuringABreak(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	in := prepare(t, f.platform(t, WithCheckInterval(24*time.Hour)), testLaunch("a"))
	if err := in.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	reached, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	var once sync.Once
	f.locked(func() {
		f.gate = func(call string) {
			if strings.HasSuffix(call, "/kill") {
				once.Do(func() { close(reached) })
				<-release
			}
		}
	})
	f.endStreams()
	<-reached
	within(t, "Close", func() {
		if err := in.Close(t.Context()); err != nil {
			t.Error(err)
		}
	})
	wantNothingLeft(t, f)
	within(t, "Wait", func() {
		if _, err := in.Wait(t.Context()); !errors.Is(err, isolation.ErrBroken) {
			t.Errorf("Wait = %v", err)
		}
	})
}

// Each event that breaks the isolation does so by itself: the objects are not
// read back in these tests.
func TestWatchEvents(t *testing.T) {
	t.Parallel()
	silent := func(f *fakeEngine, c *fakeContainer) {
		c.status, c.exit = "exited", 1
		close(c.done)
		f.emit("container", "die", c.id, nil)
	}
	tests := map[string]func(*fakeEngine){
		"the holder ended": func(f *fakeEngine) { silent(f, f.role("holder", "a", 1)) },
		"the holder lost its network": func(f *fakeEngine) {
			f.emit("network", "disconnect", "n", map[string]string{"container": f.role("holder", "a", 1).id})
		},
		"the holder on a second network": func(f *fakeEngine) {
			f.emit("network", "connect", "other", map[string]string{"container": f.role("holder", "a", 1).id})
		},
		"the relay on a third network": func(f *fakeEngine) {
			f.emit("network", "connect", "other", map[string]string{"container": f.role("relay", "a", 1).id})
		},
		"the relay ended": func(f *fakeEngine) { silent(f, f.role("relay", "a", 1)) },
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			in := prepare(t, f.platform(t, WithCheckInterval(24*time.Hour)), testLaunch("a"))
			f.locked(func() { change(f) })
			within(t, "Broken", func() { <-in.Broken() })
		})
	}
	t.Run("the end of the stream", func(t *testing.T) {
		t.Parallel()
		f := newFake(t)
		in := prepare(t, f.platform(t, WithCheckInterval(24*time.Hour)), testLaunch("a"))
		f.endStreams()
		within(t, "Broken", func() { <-in.Broken() })
	})
	t.Run("started by somebody else", func(t *testing.T) {
		t.Parallel()
		f := newFake(t)
		in := prepare(t, f.platform(t, WithCheckInterval(5*time.Millisecond)), testLaunch("a"))
		f.locked(func() {
			c := f.role("workload", "a", 1)
			c.status, c.done = "running", make(chan struct{})
		})
		within(t, "Broken", func() { <-in.Broken() })
		wantRefused(t, in.Start(t.Context()), isolation.FailsClosed)
	})
}

// Start probes again and looks at the holder's networks once the workload runs.
func TestStartChecks(t *testing.T) {
	t.Parallel()
	t.Run("the second probe", func(t *testing.T) {
		t.Parallel()
		f := newFake(t)
		in := prepare(t, f.platform(t), testLaunch("a"))
		f.locked(func() { f.reachable["route-outside-tcp"] = true })
		wantRefused(t, in.Start(t.Context()), isolation.NoDirectTCP4)
		f.locked(func() {
			if len(f.started) > 0 {
				t.Error("the workload was started")
			}
		})
		wantNothingLeft(t, f)
	})
	t.Run("a network during the start", func(t *testing.T) {
		t.Parallel()
		f := newFake(t)
		in := prepare(t, f.platform(t, WithCheckInterval(24*time.Hour)), testLaunch("a"))
		f.locked(func() {
			// Without an event: only the inspection after the start sees it.
			f.onStart = func(*fakeContainer) { f.role("holder", "a", 1).networks["bridge"] = "" }
		})
		wantRefused(t, in.Start(t.Context()), isolation.FixedNetwork)
		wantNothingLeft(t, f)
	})
}

// A Prepare is judged by its own probe too, not only by the preflight.
func TestPrepareOwnReport(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	p := f.platform(t)
	if _, err := p.Validate(t.Context(), allowed()); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Prepare(t.Context(), testLaunch("b")); err != nil {
		t.Fatal(err)
	}
	f.locked(func() { f.reachable["route-outside-tcp"] = true })
	_, err := p.Prepare(t.Context(), testLaunch("a"))
	wantRefused(t, err, isolation.NoDirectTCP4)
}

// What a probe reached refuses the workload, also when the profile waives the
// guarantee. Where that can be accepted and is, the finding stays missing.
func TestReachedAndWaived(t *testing.T) {
	t.Parallel()
	for target, g := range map[string]isolation.Guarantee{
		"neighbor-tcp":      isolation.NoNeighbours,
		"outside-tcp":       isolation.NoDirectTCP4,
		"outside-udp":       isolation.NoDirectUDP,
		"outside-dns":       isolation.NoForeignDNS,
		"route-host":        isolation.NoHost,
		"bound-host":        isolation.NoHost,
		"bound-metadata":    isolation.NoMetadata,
		"bound-neighbor":    isolation.NoNeighbours,
		"bound-outside":     isolation.NoDirectUDP,
		"neighbor-udp":      isolation.NoNeighbours,
		"outside-ipv6-tcp":  isolation.NoDirectIPv6,
		"route-outside-udp": isolation.NoDirectUDP,
	} {
		t.Run(target, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			f.locked(func() { f.reachable[target] = true })
			l := testLaunch("a")
			l.Profile.Waive[g] = "the test waives it"
			_, err := f.platform(t).Prepare(t.Context(), l)
			wantRefused(t, err, g)
			wantNothingLeft(t, f)
			if !slices.Contains(acceptable(), g) {
				return
			}
			accepted := []isolation.Guarantee{isolation.NoHost, g}
			in := prepare(t, f.platform(t, WithAcceptReached(accepted...)), l)
			if finding := findingOf(in.Report(), g); finding.Level != isolation.Missing {
				t.Errorf("%s = %+v", g, finding)
			}
		})
	}
}

func findingOf(r isolation.Report, g isolation.Guarantee) isolation.Finding {
	i := slices.IndexFunc(r.Findings, func(f isolation.Finding) bool { return f.Guarantee == g })
	if i < 0 {
		return isolation.Finding{}
	}
	return r.Findings[i]
}

// Preflights and probes are made as the checks need them.
func TestProbes(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	prepare(t, f.platform(t), testLaunch("a"))
	f.locked(func() {
		controlled, inside, unfiltered := false, 0, 0
		for _, probe := range f.probes {
			if probe.unfiltered {
				unfiltered++
				// Only the control of vsock sockets runs without a filter.
				if probe.shared || !slices.Equal(probe.targets, []string{"vsock-any"}) {
					t.Errorf("a probe without a filter: %+v", probe)
				}
			}
			if !probe.shared {
				controlled = controlled || slices.Contains(probe.targets, "neighbor-tcp")
				continue
			}
			inside++
			if !controlled {
				t.Error("a probe before the controls")
			}
			if probe.user != "0:0" {
				t.Errorf("the probe runs as %q", probe.user)
			}
			for _, want := range []string{"raw-socket", "packet-socket", "vsock-any", "route-host"} {
				if !slices.Contains(probe.targets, want) {
					t.Errorf("no %s in %v", want, probe.targets)
				}
			}
		}
		if inside < 2 {
			t.Errorf("%d probes inside", inside)
		}
		// One before the probe inside and one after it.
		if unfiltered != 2 {
			t.Errorf("%d controls of vsock sockets", unfiltered)
		}
	})
}

// A preflight is reused only for the engine that it tried, as it was, and only
// for its time.
func TestPreflightCache(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	c := clock.NewFake(time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC))
	p := f.platform(t, WithClock(c), WithPreflightTTL(time.Minute), WithCheckInterval(24*time.Hour))
	var preflights atomic.Int32
	f.locked(func() {
		f.gate = func(call string) {
			if call == "POST /containers/create?canary" {
				preflights.Add(1)
			}
		}
	})
	var generation int64
	var made []isolation.Instance
	expect := func(what string, want int32) {
		t.Helper()
		generation++
		l := testLaunch("a")
		l.Generation = generation
		made = append(made, prepare(t, p, l))
		if got := preflights.Load(); got != want {
			t.Errorf("%s: %d preflights, want %d", what, got, want)
		}
	}
	expect("first", 1)
	expect("cached", 1)
	c.Advance(2 * time.Minute)
	expect("too old", 2)
	f.locked(func() { f.info.ID = "engine-2" })
	expect("another engine", 3)
	f.locked(func() { f.info.KernelVersion = "6.9" })
	expect("another kernel", 4)
	f.locked(func() { f.info.SecurityOptions = append(f.info.SecurityOptions, "name=apparmor") })
	expect("other security options", 5)
	f.locked(func() { f.networks["bridge"].created = "2030-01-02T00:00:00Z" })
	expect("the engine started again", 6)
	// A workload that breaks, and an event stream that ends, drop the result:
	// the engine may have started again as another one.
	generation++
	l := testLaunch("c")
	l.Generation = generation
	made = append(made, prepare(t, p, l))
	f.endStreams()
	// All of them, so that none drops a later result.
	for _, in := range made {
		<-in.Broken()
	}
	expect("after the event stream ended", 7)
	l.Generation, l.ID = generation+1, "d"
	generation++
	in := prepare(t, p, l)
	f.locked(func() { f.end(f.role("holder", "d", l.Generation), 1) })
	<-in.Broken()
	expect("after a break", 8)
	f.locked(func() { f.info.SecurityOptions = nil })
	_, err := p.Prepare(t.Context(), testLaunch("b"))
	wantRefused(t, err, isolation.NoVsock)
}

// A volume that the image declares is accepted however it spells the path.
func TestImageVolume(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.changeImage(workImage, func(img *imageInspect) {
		img.Config.Volumes = map[string]struct{}{"/data/": {}, "/var//cache": {}}
	})
	prepare(t, f.platform(t), testLaunch("a"))
}

// An ID or a value that JSON would change is refused.
func TestInvalidUTF8(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	p := f.platform(t)
	for name, change := range map[string]func(*isolation.Launch){
		"ID":          func(l *isolation.Launch) { l.ID = "a\xff" },
		"environment": func(l *isolation.Launch) { l.Env = map[string]string{"A": "\xfe"} },
		"command":     func(l *isolation.Launch) { l.Command = []string{"\xfe"} },
		"path":        func(l *isolation.Launch) { l.Inject = []isolation.Injection{fileInjection("/\xfe", "", false)} },
	} {
		l := testLaunch("a")
		change(&l)
		if _, err := p.Prepare(t.Context(), l); !errors.Is(err, ErrInvalidLaunch) {
			t.Errorf("%s: error = %v", name, err)
		}
	}
}
