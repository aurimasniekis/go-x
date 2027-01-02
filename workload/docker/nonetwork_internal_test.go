package docker

import (
	"bytes"
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
)

// offlineLaunch is a launch for PrepareNoNetwork with the zero Profile.
func offlineLaunch(id string) isolation.Launch {
	return isolation.Launch{ID: id, Generation: 1, Image: workImage}
}

func prepareOffline(t *testing.T, p *Platform, l isolation.Launch) isolation.Instance {
	t.Helper()
	in, err := p.PrepareNoNetwork(t.Context(), l)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := in.Close(context.WithoutCancel(t.Context())); err != nil {
			t.Log(err)
		}
	})
	return in
}

func waitBroken(t *testing.T, in isolation.Instance) {
	t.Helper()
	select {
	case <-in.Broken():
	case <-time.After(10 * time.Second):
		t.Fatal("not broken")
	}
	if _, err := in.Wait(t.Context()); !errors.Is(err, isolation.ErrBroken) {
		t.Errorf("Wait = %v", err)
	}
}

// A workload without a network needs no waiver, no gateway and no uplink, and
// gets a holder, its own container and nothing else.
func TestNoNetwork(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.locked(func() {
		f.gatewayUp = false
		delete(f.networks, "bridge")
	})
	p := f.platform(t)
	report, err := p.ValidateNoNetwork(t.Context(), isolation.Profile{})
	if err != nil {
		t.Fatal(err)
	}
	if !report.NoNetwork {
		t.Error("the report of ValidateNoNetwork does not say NoNetwork")
	}
	wantNothingLeft(t, f)

	in := prepareOffline(t, p, offlineLaunch("a"))
	r := in.Report()
	if !r.NoNetwork || r.Check(isolation.Profile{}) != nil || len(r.Waivers) != 0 {
		t.Errorf("report = %+v: %v", r, r.Check(isolation.Profile{}))
	}
	for _, finding := range r.Findings {
		if strings.HasPrefix(string(finding.Guarantee), "gateway.") {
			t.Error("finding of the gateway:", finding.Guarantee)
		}
		if strings.Contains(finding.Detail, "rp_filter") {
			t.Errorf("%s: %s", finding.Guarantee, finding.Detail)
		}
		if finding.Guarantee == isolation.NoHost &&
			(finding.Level != isolation.Enforced || !slices.Contains(finding.Probes, "bound_udp")) {
			t.Errorf("no_host: %+v", finding)
		}
	}

	f.locked(func() {
		var roles []string
		for _, c := range f.containers {
			roles = append(roles, roleOf(c.name))
		}
		slices.Sort(roles)
		if want := []string{"holder", "workload"}; !slices.Equal(roles, want) {
			t.Errorf("containers %v, want %v", roles, want)
		}
		if len(f.volumes) != 0 || len(f.networks) != 1 {
			t.Errorf("%d volumes, %d networks", len(f.volumes), len(f.networks))
		}
		holder := f.role("holder", "a", 1)
		h := holder.spec.HostConfig
		if h.NetworkMode != "none" || !slices.Equal(h.DNS, []string{"127.0.0.1"}) ||
			!slices.Equal(h.DNSSearch, []string{"."}) || len(h.Sysctls) != 0 {
			t.Errorf("holder: %s", fmtConfig(h))
		}
		if got := f.role("workload", "a", 1).spec.HostConfig.NetworkMode; got != "container:"+holder.id {
			t.Error("the workload is in", got)
		}
	})

	shared := func() (n int) {
		f.mu.Lock()
		defer f.mu.Unlock()
		for _, seen := range f.probes {
			if seen.shared && slices.Contains(seen.targets, "interface-any") && slices.Contains(seen.targets, "bound-host") {
				n++
			}
		}
		return n
	}
	// Once in each preflight, which ran twice, and once in Prepare.
	before := shared()
	if err := in.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if shared() != before+1 {
		t.Error("Start did not probe from the holder's namespace")
	}
}

func TestNoNetworkFiles(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	p := f.platform(t)
	l := offlineLaunch("a")
	l.Inject = []isolation.Injection{fileInjection("/run/data", "data", false)}
	prepareOffline(t, p, l)
	f.locked(func() {
		if len(f.volumes) != 1 || len(f.containers) != 3 {
			t.Errorf("%d volumes, %d containers", len(f.volumes), len(f.containers))
		}
		m := f.role("workload", "a", 1).spec.HostConfig.Mounts
		if len(m) != 1 || m[0].Target != "/run/data" || !m[0].ReadOnly {
			t.Errorf("mounts %+v", m)
		}
	})
}

// A network attached to the holder is found, before and after the start, by
// its events also when it was detached again, and by reading back when the
// events said nothing.
func TestNoNetworkAttach(t *testing.T) {
	t.Parallel()
	changes := map[string]func(*fakeEngine, *fakeContainer){
		"attached": (*fakeEngine).attach,
		"attached and detached": func(f *fakeEngine, holder *fakeContainer) {
			f.attach(holder)
			f.detach(holder)
		},
		"attached without an event": func(_ *fakeEngine, holder *fakeContainer) {
			delete(holder.networks, "none")
			holder.networks["bridge"] = "172.17.0.9"
		},
	}
	for name, change := range changes {
		for _, started := range []bool{false, true} {
			t.Run(name+map[bool]string{false: "/prepared", true: "/running"}[started], func(t *testing.T) {
				t.Parallel()
				f := newFake(t)
				p := f.platform(t, WithCheckInterval(20*time.Millisecond))
				in := prepareOffline(t, p, offlineLaunch("a"))
				if started {
					if err := in.Start(t.Context()); err != nil {
						t.Fatal(err)
					}
				}
				f.locked(func() { change(f, f.role("holder", "a", 1)) })
				waitBroken(t, in)
				if !started {
					wantRefused(t, in.Start(t.Context()), isolation.FailsClosed)
					f.locked(func() {
						if len(f.started) > 0 {
							t.Error("the workload was started")
						}
					})
					return
				}
				f.locked(func() {
					if c := f.role("workload", "a", 1); c != nil && c.status == "running" {
						t.Error("the workload still runs")
					}
				})
			})
		}
	}
}

// Start reads back for itself: it does not wait for the watch.
func TestNoNetworkStartReadsBack(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	in := prepareOffline(t, f.platform(t, WithCheckInterval(time.Hour)), offlineLaunch("a"))
	f.locked(func() {
		holder := f.role("holder", "a", 1)
		delete(holder.networks, "none")
		holder.networks["bridge"] = "172.17.0.9"
	})
	wantRefused(t, in.Start(t.Context()), isolation.FixedNetwork)
	wantNothingLeft(t, f)
	if len(f.started) > 0 {
		t.Error("the workload was started")
	}
}

// What is read back of a workload without a network refuses whatever is
// waived, and what is reached refuses too.
func TestNoNetworkRefusals(t *testing.T) {
	t.Parallel()
	container := func(role string, change func(*containerInspect)) func(*fakeEngine) {
		return func(f *fakeEngine) {
			f.tamper = func(r string, o any) {
				if c, ok := o.(*containerInspect); ok && r == role {
					change(c)
				}
			}
		}
	}
	reached := func(target string) func(*fakeEngine) {
		return func(f *fakeEngine) { f.reachable[target] = true }
	}
	second := func(c *containerInspect) {
		c.NetworkSettings.Networks["other"] = c.NetworkSettings.Networks["none"]
	}
	tests := map[string]struct {
		change func(*fakeEngine)
		want   isolation.Guarantee
	}{
		"holder with a second network": {container("holder", second), isolation.FixedNetwork},
		"holder with another network": {container("holder", func(c *containerInspect) {
			second(c)
			delete(c.NetworkSettings.Networks, "none")
		}), isolation.FixedNetwork},
		"holder with no entry": {container("holder", func(c *containerInspect) {
			clear(c.NetworkSettings.Networks)
		}), isolation.FixedNetwork},
		"holder in another mode": {container("holder", func(c *containerInspect) {
			c.HostConfig.NetworkMode = "bridge"
		}), isolation.FixedNetwork},
		"holder with another DNS": {container("holder", func(c *containerInspect) {
			c.HostConfig.DNS = []string{"192.0.2.1"}
		}), isolation.NoForeignDNS},
		"workload with a network": {container("workload", func(c *containerInspect) {
			c.NetworkSettings.Networks["other"] = c.NetworkSettings.Networks[""]
		}), isolation.FixedNetwork},
		"workload elsewhere": {container("workload", func(c *containerInspect) {
			c.HostConfig.NetworkMode = "none"
		}), isolation.FixedNetwork},
		"an interface": {reached("interface-any"), isolation.NoDirectTCP4},
		"the host":     {reached("bound-host"), isolation.NoHost},
		"a route":      {reached("route-metadata"), isolation.NoMetadata},
		"a neighbor":   {reached("neighbor-tcp"), isolation.NoNeighbours},
		"vsock":        {reached("vsock-any"), isolation.NoVsock},
	}
	waived := map[isolation.Guarantee]string{}
	for _, g := range isolation.Guarantees() {
		waived[g] = "the test waives it"
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			p := f.platform(t)
			if _, err := p.ValidateNoNetwork(t.Context(), isolation.Profile{}); err != nil {
				t.Fatal(err)
			}
			f.locked(func() { tt.change(f) })
			for _, profile := range []isolation.Profile{{}, {Waive: waived}} {
				l := offlineLaunch("a")
				l.Profile = profile
				_, err := p.PrepareNoNetwork(t.Context(), l)
				wantRefused(t, err, tt.want)
				if err != nil && strings.Contains(err.Error(), "rp_filter") {
					t.Error("advice about rp_filter without a network:", err)
				}
				wantNothingLeft(t, f)
			}
		})
	}
}

// Without an address of the host to try, network.no_host is not shown.
func TestNoNetworkNoHostAddress(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.locked(func() {
		f.tamper = func(_ string, o any) {
			if n, ok := o.(*networkInspect); ok {
				n.IPAM.Config[0].Gateway = ""
			}
		}
	})
	_, err := f.platform(t).ValidateNoNetwork(t.Context(), isolation.Profile{})
	wantRefused(t, err, isolation.NoHost)
	if msg := err.Error(); !strings.Contains(msg, "no address of its host") || strings.Contains(msg, "rp_filter") {
		t.Error("the refusal:", msg)
	}
	wantNothingLeft(t, f)
}

// A network that is attached while Start starts the workload is found: by Start
// itself where no event told of it, and else at the latest by the watch.
func TestNoNetworkAttachDuringStart(t *testing.T) {
	t.Parallel()
	silent := func(_ *fakeEngine, holder *fakeContainer) {
		delete(holder.networks, "none")
		holder.networks["bridge"] = "172.17.0.9"
	}
	tests := map[string]struct {
		change func(*fakeEngine, *fakeContainer)
		silent bool
	}{
		"attached": {change: (*fakeEngine).attach},
		"attached and detached": {change: func(f *fakeEngine, holder *fakeContainer) {
			f.attach(holder)
			f.detach(holder)
		}},
		"attached without an event": {change: silent, silent: true},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			in := prepareOffline(t, f.platform(t, WithCheckInterval(time.Hour)), offlineLaunch("a"))
			f.locked(func() { f.onStart = func(*fakeContainer) { tt.change(f, f.role("holder", "a", 1)) } })
			err := in.Start(t.Context())
			switch {
			case tt.silent:
				wantRefused(t, err, isolation.FixedNetwork)
				wantNothingLeft(t, f)
			case err == nil:
				// The event arrived after Start had looked.
				waitBroken(t, in)
			}
		})
	}
}

// Start probes again, and what that probe reaches refuses.
func TestNoNetworkStartProbes(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	in := prepareOffline(t, f.platform(t), offlineLaunch("a"))
	f.locked(func() { f.reachable["interface-any"] = true })
	wantRefused(t, in.Start(t.Context()), isolation.NoDirectTCP4)
	wantNothingLeft(t, f)
	if len(f.started) > 0 {
		t.Error("the workload was started")
	}
}

// An event breaks a workload without a network also where what is read back
// says nothing.
func TestNoNetworkEvents(t *testing.T) {
	t.Parallel()
	of := func(action, role string) func(*fakeEngine) {
		return func(f *fakeEngine) { f.emit("container", action, f.role(role, "a", 1).id, nil) }
	}
	tests := map[string]func(*fakeEngine){
		"the holder died":      of("die", "holder"),
		"the holder destroyed": of("destroy", "holder"),
		"the holder paused":    of("pause", "holder"),
		"the workload's network": func(f *fakeEngine) {
			f.emit("network", "connect", "bridge-id", map[string]string{"container": f.role("workload", "a", 1).id})
		},
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			f := newFake(t)
			in := prepareOffline(t, f.platform(t, WithCheckInterval(time.Hour)), offlineLaunch("a"))
			f.locked(func() { change(f) })
			waitBroken(t, in)
		})
	}
}

// A workload that somebody else started is found without an event.
func TestNoNetworkStartedElsewhere(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	in := prepareOffline(t, f.platform(t, WithCheckInterval(20*time.Millisecond)), offlineLaunch("a"))
	f.locked(func() { f.role("workload", "a", 1).status = "running" })
	waitBroken(t, in)
	if _, err := in.Wait(t.Context()); err == nil || !strings.Contains(err.Error(), foreignStart) {
		t.Error(err)
	}
}

// What the preflight disproved stays disproved in the report of a workload,
// also where its own probe shows nothing of it.
func TestNoNetworkPreflightDisproves(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	p := f.platform(t, WithAcceptReached(isolation.NoHost))
	profile := isolation.Profile{Waive: map[isolation.Guarantee]string{isolation.NoHost: "the test accepts it"}}
	f.locked(func() { f.reachable["bound-host"] = true })
	if _, err := p.ValidateNoNetwork(t.Context(), profile); err != nil {
		t.Fatal(err)
	}
	f.locked(func() { delete(f.reachable, "bound-host") })
	l := offlineLaunch("a")
	l.Profile = profile
	for _, finding := range prepareOffline(t, p, l).Report().Findings {
		if finding.Guarantee == isolation.NoHost && finding.Level != isolation.Missing {
			t.Errorf("no_host: %+v", finding)
		}
	}
}

// Both the probe and its control look for an interface.
func TestNoNetworkInterfaceControl(t *testing.T) {
	t.Parallel()
	r, err := newFake(t).platform(t).ValidateNoNetwork(t.Context(), isolation.Profile{})
	if err != nil {
		t.Fatal(err)
	}
	for _, finding := range r.Findings {
		if finding.Guarantee == isolation.NoDirectTCP4 && !slices.Contains(finding.Probes, "interface") {
			t.Errorf("no interface probe with a control: %+v", finding)
		}
	}
}

// The preflight of one mode does not stand for the other.
func TestPreflightsOfModes(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	p := f.platform(t)
	prepareOffline(t, p, offlineLaunch("a"))
	f.locked(func() { f.gatewayUp = false })
	_, err := p.Prepare(t.Context(), testLaunch("b"))
	wantRefused(t, err, isolation.GatewayReachable)
}

func TestLaunchPorts(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	p := f.platform(t)
	empty := testLaunch("a")
	empty.Ports = []uint16{}
	offline := offlineLaunch("b")
	offline.Ports = []uint16{}
	for name, prepare := range map[string]func() error{
		"Prepare":          func() error { _, err := p.Prepare(t.Context(), empty); return err },
		"PrepareNoNetwork": func() error { _, err := p.PrepareNoNetwork(t.Context(), offline); return err },
	} {
		if err := prepare(); !errors.Is(err, ErrInvalidLaunch) {
			t.Errorf("%s = %v", name, err)
		}
	}
	wantNothingLeft(t, f)

	// Ports of the caller's choice are all the relay answers, and all are
	// probed.
	extra := testLaunch("c")
	extra.Ports = []uint16{8443, 22, 443}
	in := prepare(t, p, extra)
	f.locked(func() {
		config, _ := f.relayConfig(f.role("relay", "c", 1))
		if !slices.Equal(config.Ports, []uint16{22, 443, 8443}) {
			t.Error("ports", config.Ports)
		}
		last := f.probes[len(f.probes)-1]
		for _, name := range []string{"relay-tcp-22", "relay-tcp-443", "relay-tcp-8443"} {
			if !slices.Contains(last.targets, name) {
				t.Error("not probed:", name)
			}
		}
	})
	if err := in.Start(t.Context()); err != nil {
		t.Error(err)
	}
}

func TestFollowLogs(t *testing.T) {
	t.Parallel()
	follower := func(t *testing.T, opts ...Option) (*fakeEngine, isolation.Instance, isolation.LogFollower) {
		t.Helper()
		f := newFake(t)
		in := prepareOffline(t, f.platform(t, opts...), offlineLaunch("a"))
		l, ok := in.(isolation.LogFollower)
		if !ok {
			t.Fatal("no LogFollower")
		}
		return f, in, l
	}
	start := func(t *testing.T, f *fakeEngine, in isolation.Instance, output string) {
		t.Helper()
		if err := in.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		f.locked(func() { f.write(f.role("workload", "a", 1), 1, output) })
	}
	t.Run("state", func(t *testing.T) {
		t.Parallel()
		f, in, l := follower(t)
		var out bytes.Buffer
		if err := l.FollowLogs(t.Context(), &out, &out); !errors.Is(err, ErrState) {
			t.Error("before Start:", err)
		}
		start(t, f, in, "line\n")
		if err := in.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		if err := l.FollowLogs(t.Context(), &out, &out); !errors.Is(err, ErrState) {
			t.Error("after Close:", err)
		}
	})
	t.Run("limit", func(t *testing.T) {
		t.Parallel()
		f, in, l := follower(t, WithLogLimit(3))
		start(t, f, in, "123456")
		var out bytes.Buffer
		if err := l.FollowLogs(t.Context(), &out, &out); !errors.Is(err, ErrTooLarge) || out.String() != "123" {
			t.Errorf("%q, %v", out.String(), err)
		}
		// The stream is closed, although the workload still runs.
		select {
		case <-f.followEnded:
		case <-time.After(10 * time.Second):
			t.Error("the stream is still open")
		}
	})
	// What the stream did not bring is read after the end of the workload,
	// whether or not the workload was still seen running.
	t.Run("output after the stream", func(t *testing.T) {
		t.Parallel()
		tests := map[string]struct {
			endAt   int32  // the inspection before which the workload writes and ends
			rotated string // what the engine holds then, if it rotated
			want    string
			err     error
		}{
			"ended at once":              {endAt: 1, want: "line\ntail\n"},
			"seen running":               {endAt: 2, want: "line\ntail\n"},
			"rotated, ended at once":     {endAt: 1, rotated: "new", want: "line\n"},
			"rotated, seen running":      {endAt: 2, rotated: "new", want: "line\n", err: errStream},
			"other output, seen running": {endAt: 2, rotated: "other output\n", want: "line\n", err: errStream},
		}
		for name, tt := range tests {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				f, in, l := follower(t, WithCheckInterval(time.Hour))
				start(t, f, in, "line\n")
				var work string
				f.locked(func() { work = f.role("workload", "a", 1).id })
				var inspections atomic.Int32
				f.locked(func() {
					f.gate = func(call string) {
						if call != "GET /containers/"+work+"/json" || inspections.Add(1) != tt.endAt {
							return
						}
						f.locked(func() {
							c := f.containers[work]
							f.write(c, 1, "tail\n")
							f.end(c, 0)
							if tt.rotated != "" {
								c.output = frame(1, []byte(tt.rotated))
							}
						})
					}
				})
				out := &signalWriter{wrote: make(chan struct{}, 1)}
				result := make(chan error, 1)
				go func() { result <- l.FollowLogs(t.Context(), out, out) }()
				<-out.wrote
				f.locked(func() { close(f.followsCut) })
				err := <-result
				if !errors.Is(err, tt.err) || out.String() != tt.want {
					t.Errorf("%q, %v", out.String(), err)
				}
			})
		}
	})
	t.Run("closed while followed", func(t *testing.T) {
		t.Parallel()
		f, in, l := follower(t, WithCheckInterval(time.Hour))
		start(t, f, in, "line\n")
		var once sync.Once
		f.locked(func() {
			work := f.role("workload", "a", 1).id
			f.gate = func(call string) {
				if call == "GET /containers/"+work+"/json" {
					once.Do(func() {
						if err := in.Close(context.WithoutCancel(t.Context())); err != nil {
							t.Error(err)
						}
					})
				}
			}
		})
		out := &signalWriter{wrote: make(chan struct{}, 1)}
		result := make(chan error, 1)
		go func() { result <- l.FollowLogs(t.Context(), out, out) }()
		<-out.wrote
		f.locked(func() { close(f.followsCut) })
		if err := <-result; !errors.Is(err, ErrState) {
			t.Error(err)
		}
	})
	// A stream that ends while the workload runs is not all of its output.
	t.Run("stream ends", func(t *testing.T) {
		t.Parallel()
		f, in, l := follower(t)
		start(t, f, in, "line\n")
		wrote := &signalWriter{wrote: make(chan struct{}, 1)}
		result := make(chan error, 1)
		go func() { result <- l.FollowLogs(t.Context(), wrote, wrote) }()
		<-wrote.wrote
		f.locked(func() { close(f.followsCut) })
		if err := <-result; !errors.Is(err, errStream) {
			t.Error(err)
		}
	})
	t.Run("cannot inspect", func(t *testing.T) {
		t.Parallel()
		f, in, l := follower(t)
		start(t, f, in, "line\n")
		if err := f.exit("a"); err != nil {
			t.Fatal(err)
		}
		defer f.failOn("GET /containers/c[0-9]+/json")()
		var out bytes.Buffer
		if err := l.FollowLogs(t.Context(), &out, &out); !errors.As(err, new(*EngineError)) {
			t.Error(err)
		}
	})
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		f, in, l := follower(t)
		start(t, f, in, "line\n")
		defer f.failOn(`/logs\?follow`)()
		var out bytes.Buffer
		if err := l.FollowLogs(t.Context(), &out, &out); !errors.As(err, new(*EngineError)) {
			t.Error(err)
		}
	})
}

// exit ends the workload of an ID.
func (f *fakeEngine) exit(id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.role("workload", id, 1)
	if c == nil {
		return errors.New("no workload")
	}
	f.end(c, 0)
	return nil
}

// signalWriter keeps what was written to it and says that something was.
type signalWriter struct {
	syncBuffer

	wrote chan struct{}
}

func (w *signalWriter) Write(p []byte) (int, error) {
	_, _ = w.syncBuffer.Write(p)
	select {
	case w.wrote <- struct{}{}:
	default:
	}
	return len(p), nil
}
