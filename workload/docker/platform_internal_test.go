package docker

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/workload/isolation"
)

func TestNewOptions(t *testing.T) {
	t.Parallel()
	engine := Engine{URL: "http://engine.invalid"}
	good := []Option{
		WithNamePrefix("abc"), WithUplinkNetwork("net"), WithSubnetPool(netip.MustParsePrefix("10.9.0.0/24")),
		WithMinimumVersion("28.1.0"), With32BitSockets(), WithProcessLimit(0), WithMemoryLimit(6 << 20), WithEngineLogSize(1), WithPreflightTTL(time.Second),
		WithCheckInterval(time.Second), WithReadyTimeout(time.Second), WithCallTimeout(time.Second),
		WithLogLimit(1), WithClock(clock.System()), WithLogger(slog.New(slog.DiscardHandler)),
	}
	if _, err := New(engine, testGateway(), binaries{}, good...); err != nil {
		t.Fatal(err)
	}
	bad := map[string]Option{
		"nil": nil, "prefix": WithNamePrefix("a b"), "uplink": WithUplinkNetwork(""),
		"pool": WithSubnetPool(netip.MustParsePrefix("10.0.0.0/30")), "version": WithMinimumVersion("x"),
		"processes": WithProcessLimit(-1), "memory": WithMemoryLimit(1), "log size": WithEngineLogSize(0), "TTL": WithPreflightTTL(-1), "interval": WithCheckInterval(0),
		"ready": WithReadyTimeout(0), "call": WithCallTimeout(-1), "logs": WithLogLimit(0),
		"clock": WithClock(nil),
	}
	for name, o := range bad {
		if _, err := New(engine, testGateway(), binaries{}, o); !errors.Is(err, ErrInvalidOption) {
			t.Errorf("%s: error = %v", name, err)
		}
	}
	loopback := testGateway()
	loopback.Address = netip.MustParseAddrPort("127.0.0.1:1")
	noRoots := testGateway()
	noRoots.RootsPEM = nil
	for name, call := range map[string]func() error{
		"engine URL": func() error { _, err := New(Engine{URL: "http://a@b"}, testGateway(), binaries{}); return err },
		"loopback":   func() error { _, err := New(engine, loopback, binaries{}); return err },
		"roots":      func() error { _, err := New(engine, noRoots, binaries{}); return err },
		"binaries":   func() error { _, err := New(engine, testGateway(), nil); return err },
	} {
		if err := call(); !errors.Is(err, ErrInvalidOption) {
			t.Errorf("%s: error = %v", name, err)
		}
	}
}

func TestInvalidLaunch(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	p := f.platform(t)
	tests := map[string]func(*isolation.Launch){
		"no ID":              func(l *isolation.Launch) { l.ID = "" },
		"negative":           func(l *isolation.Launch) { l.Generation = -1 },
		"no image":           func(l *isolation.Launch) { l.Image = "" },
		"bad image":          func(l *isolation.Launch) { l.Image = "a/../b" },
		"env name":           func(l *isolation.Launch) { l.Env = map[string]string{"A=B": ""} },
		"command":            func(l *isolation.Launch) { l.Command = []string{"a\x00"} },
		"relative injection": func(l *isolation.Launch) { l.Inject = []isolation.Injection{fileInjection("a", "", false)} },
		"same path": func(l *isolation.Launch) {
			l.Inject = []isolation.Injection{fileInjection("/a", "", false), fileInjection("/a", "", false)}
		},
		"no opener": func(l *isolation.Launch) { l.Inject = []isolation.Injection{{Path: "/a"}} },
		"copy and ro": func(l *isolation.Launch) {
			l.ReadOnly, l.Inject = true, []isolation.Injection{fileInjection("/a", "", true)}
		},
		"port 53":        func(l *isolation.Launch) { l.Ports = []uint16{53} },
		"port twice":     func(l *isolation.Launch) { l.Ports = []uint16{80, 80} },
		"small subnet":   func(l *isolation.Launch) { l.Subnet = netip.MustParsePrefix("10.0.0.0/30") },
		"gateway inside": func(l *isolation.Launch) { l.Subnet = netip.MustParsePrefix("192.0.2.0/24") },
	}
	for name, change := range tests {
		l := testLaunch("a")
		change(&l)
		if _, err := p.Prepare(t.Context(), l); !errors.Is(err, ErrInvalidLaunch) {
			t.Errorf("%s: error = %v", name, err)
		}
		wantNothingLeft(t, f)
	}
}

func TestTokenErrors(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	p := f.platform(t)
	sources := map[string]tokenSource{
		"nil":     nil,
		"fail":    func(context.Context) (string, time.Time, error) { return "", time.Time{}, errors.New("secret-value") },
		"empty":   staticToken(""),
		"newline": staticToken("a\nb"),
		"expired": func(context.Context) (string, time.Time, error) { return "x", time.Unix(1, 0), nil },
	}
	for name, source := range sources {
		l := testLaunch("a")
		l.GatewayToken = source
		_, err := p.Prepare(t.Context(), l)
		if !errors.Is(err, ErrGatewayToken) || strings.Contains(err.Error(), "secret-value") {
			t.Errorf("%s: error = %v", name, err)
		}
		wantNothingLeft(t, f)
	}
}

// A workload without DNS, with a pulled image, a copied file, the image's own
// command and its own subnet.
func TestPrepareVariants(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	f.locked(func() { f.pullable["pulled:latest"] = true })
	p := f.platform(t)
	l := testLaunch("a")
	l.DNS, l.Image, l.Command, l.Wrap = false, "pulled", nil, []string{"/run/wrap"}
	l.Inject = []isolation.Injection{fileInjection("/etc/x", "copied", true)}
	l.Env = map[string]string{"B": "2", "A": "1"}
	l.Subnet = netip.MustParsePrefix("10.5.0.0/28")
	in := prepare(t, p, l)
	f.locked(func() {
		c := f.role("workload", "a", 1)
		if got := strings.Join(c.spec.Env, " "); got != "A=1 B=2" {
			t.Errorf("env = %q", got)
		}
		if string(c.files["/etc/x"]) != "copied" {
			t.Errorf("files = %q", c.files)
		}
		config, _ := f.relayConfig(f.role("relay", "a", 1))
		if config.DNS {
			t.Error("the relay serves DNS")
		}
	})
	if err := in.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := in.Logs(t.Context(), io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if err := in.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := in.Logs(t.Context(), io.Discard, io.Discard); !errors.Is(err, ErrState) {
		t.Errorf("Logs after Close = %v", err)
	}
	wantNothingLeft(t, f)

	l.Image = "absent"
	_, err := p.Prepare(t.Context(), l)
	if !errors.As(err, new(*EngineError)) || strings.Contains(err.Error(), "\n") {
		t.Errorf("error = %v", err)
	}
	wantNothingLeft(t, f)
}

// The relay's token is renewed, and taken away once it has expired and no
// other one can be had.
func TestTokenRenewal(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	start := time.Date(2030, 1, 1, 0, 0, 0, 0, time.UTC)
	c := clock.NewFake(start)
	p := f.platform(t, WithClock(c), WithCheckInterval(24*time.Hour))
	var calls atomic.Int32
	l := testLaunch("a")
	l.GatewayToken = func(context.Context) (string, time.Time, error) {
		switch calls.Add(1) {
		case 1:
			return goodToken, c.Now().Add(time.Minute), nil
		case 2:
			return "second", c.Now().Add(time.Minute), nil
		}
		return "", time.Time{}, errors.New("no more")
	}
	prepare(t, p, l)
	token := func() (got string) {
		f.locked(func() { _, got = f.relayConfig(f.role("relay", "a", 1)) })
		return got
	}
	wait := func(want string) {
		t.Helper()
		for range 2000 {
			if token() == want {
				return
			}
			c.Advance(5 * time.Second)
			<-time.After(time.Millisecond)
		}
		t.Fatalf("the token is %d bytes, want %d", len(token()), len(want))
	}
	wait("second")
	wait("")
}

// A relay that lost its interface is started again; one that ended for another
// reason breaks the isolation, and so does what only reading back shows.
func TestWatch(t *testing.T) {
	t.Parallel()
	running := func(t *testing.T) (*fakeEngine, isolation.Instance) {
		t.Helper()
		f := newFake(t)
		in := prepare(t, f.platform(t, WithCheckInterval(5*time.Millisecond)), testLaunch("a"))
		if err := in.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		return f, in
	}
	broken := func(t *testing.T, in isolation.Instance) {
		t.Helper()
		if _, err := in.Wait(t.Context()); !errors.Is(err, isolation.ErrBroken) {
			t.Errorf("Wait = %v", err)
		}
	}
	t.Run("interface lost", func(t *testing.T) {
		t.Parallel()
		f, in := running(t)
		f.locked(func() { f.end(f.role("relay", "a", 1), 75) })
		for up := false; !up; {
			select {
			case <-in.Broken():
				t.Fatal("broken")
			case <-time.After(time.Millisecond):
			}
			f.locked(func() { up = f.role("relay", "a", 1).status == "running" })
		}
		select {
		case <-in.Broken():
			t.Error("broken")
		default:
		}
	})
	t.Run("changed without an event", func(t *testing.T) {
		t.Parallel()
		f, in := running(t)
		f.locked(func() { f.role("holder", "a", 1).spec.HostConfig.DNS = []string{"1.1.1.1"} })
		broken(t, in)
	})
	t.Run("another engine", func(t *testing.T) {
		t.Parallel()
		f, in := running(t)
		f.locked(func() { f.info.ID = "engine-2" })
		broken(t, in)
	})
	t.Run("another container on the network", func(t *testing.T) {
		t.Parallel()
		f, in := running(t)
		f.locked(func() {
			network := f.role("holder", "a", 1).spec.NetworkingConfig
			for name := range network.EndpointsConfig {
				f.emit("network", "connect", f.networks[name].id, map[string]string{"container": "intruder"})
			}
		})
		broken(t, in)
	})
	t.Run("the stop cannot be confirmed", func(t *testing.T) {
		t.Parallel()
		f, in := running(t)
		restore := f.failOn("/containers/")
		defer restore()
		f.endStreams()
		if _, err := in.Wait(t.Context()); !errors.Is(err, isolation.ErrStopUnconfirmed) {
			t.Errorf("Wait = %v", err)
		}
	})
	t.Run("before the start", func(t *testing.T) {
		t.Parallel()
		f := newFake(t)
		in := prepare(t, f.platform(t), testLaunch("a"))
		f.locked(func() { f.info.ID = "engine-2" })
		select {
		case <-in.Broken():
		default:
		}
		wantRefused(t, in.Start(t.Context()), isolation.VerifiedFirst)
		wantNothingLeft(t, f)
	})
}

// Sweep removes the leftovers of a process that died, and of its validations.
func TestSweep(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	dead := f.platform(t)
	for _, id := range []string{"gone", "kept"} {
		if _, err := dead.Prepare(t.Context(), testLaunch(id)); err != nil {
			t.Fatal(err)
		}
	}
	restore := f.failOn("DELETE /")
	if _, err := dead.Validate(t.Context(), allowed()); err == nil {
		t.Fatal("a validation that cannot clean up succeeded")
	}
	p := f.platform(t)
	if _, err := p.Sweep(t.Context(), func(string, int64) bool { return false }); err == nil {
		t.Error("a sweep that cannot remove succeeded")
	}
	restore()
	n, err := p.Sweep(t.Context(), func(id string, _ int64) bool { return id == "kept" })
	if err != nil || n != 1 {
		t.Fatalf("Sweep = %d, %v", n, err)
	}
	for _, name := range f.left() {
		f.locked(func() {
			for _, c := range f.containers {
				if strings.HasSuffix(name, c.name) && c.spec.Labels[labelID] != "kept" {
					t.Errorf("left %s", name)
				}
			}
		})
	}
	if _, err := p.Sweep(t.Context(), nil); !errors.Is(err, ErrInvalidOption) {
		t.Errorf("nil keep: %v", err)
	}
}

// The platform of a second process finds the objects of the first.
func TestPrepareExisting(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	prepare(t, f.platform(t), testLaunch("a"))
	before := f.left()
	if _, err := f.platform(t).Prepare(t.Context(), testLaunch("a")); !errors.Is(err, ErrExists) {
		t.Errorf("error = %v", err)
	}
	if got := f.left(); len(got) != len(before) {
		t.Errorf("objects changed: %v", got)
	}
}

// A workload's network that somebody else attached to is removed all the same.
func TestRemoveForeignEndpoint(t *testing.T) {
	t.Parallel()
	f := newFake(t)
	in := prepare(t, f.platform(t), testLaunch("a"))
	f.locked(func() {
		for name := range f.role("holder", "a", 1).spec.NetworkingConfig.EndpointsConfig {
			c := &fakeContainer{id: "other", name: "other", status: "running", networks: map[string]string{}, done: make(chan struct{})}
			f.containers[c.id] = c
			f.connect(name, c, "")
		}
	})
	if err := in.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	if left := f.left(); len(left) != 1 || left[0] != "container other" {
		t.Errorf("left = %v", left)
	}
}
