package workload_test

import (
	"bytes"
	"context"
	"errors"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"

	workload "github.com/aurimasniekis/go-x/workload/core"
	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/isolationtest"
)

func isolatedSpec() workload.Spec {
	s := spec()
	s.Isolation.Network = workload.NoNetwork
	return s
}

// wrapped hides the optional interfaces of a platform, as a caller's wrapper
// does.
type wrapped struct{ isolation.Platform }

// A platform without the interface is not asked for anything, and never for a
// workload with a gateway instead.
func TestNoNetworkUnsupported(t *testing.T) {
	t.Parallel()
	for name, hide := range map[string]func(*isolationtest.Fake) isolation.Platform{
		"a platform from before": (*isolationtest.Fake).Basic,
		"a wrapper":              func(f *isolationtest.Fake) isolation.Platform { return wrapped{f} },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			r, err := workload.New(hide(e.platform.Fake), e.binaries, e.access)
			if err != nil {
				t.Fatal(err)
			}
			_, startErr := r.Start(t.Context(), isolatedSpec())
			_, validateErr := r.Validate(t.Context(), isolatedSpec())
			for _, err := range []error{startErr, validateErr} {
				if !errors.Is(err, workload.ErrInvalidSpec) || !errors.Is(err, workload.ErrUnsupported) {
					t.Errorf("error = %v", err)
				}
			}
			e.nothingLeft(t)
			if len(e.access.starts) != 0 {
				t.Error("the Access was asked")
			}
		})
	}
}

func TestNoNetworkSpec(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		change func(*workload.Spec)
	}{
		{"policies", func(s *workload.Spec) { s.Policies = []string{"registry"} }},
		{"no transparent access", func(s *workload.Spec) { s.Gateway.NoTransparent = true }},
		{"no DNS", func(s *workload.Spec) { s.Gateway.NoDNS = true }},
		{"no proxy", func(s *workload.Spec) { s.Gateway.NoProxy = true }},
		{"TLS mode", func(s *workload.Spec) { s.Gateway.TLS = workload.TLSRequired }},
		{"extra port", func(s *workload.Spec) { s.Gateway.Ports = []uint16{8443} }},
		{"gateway reachable", func(s *workload.Spec) { s.Isolation.Require = []isolation.Guarantee{isolation.GatewayReachable} }},
		{"arrival identity", func(s *workload.Spec) { s.Isolation.Require = []isolation.Guarantee{isolation.ArrivalIdentity} }},
		{"no routing", func(s *workload.Spec) { s.Isolation.Require = []isolation.Guarantee{isolation.NoRouting} }},
		{"unknown guarantee", func(s *workload.Spec) { s.Isolation.Require = []isolation.Guarantee{"network.nothing"} }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			s := isolatedSpec()
			tt.change(&s)
			if _, err := e.runner(t).Start(t.Context(), s); !errors.Is(err, workload.ErrInvalidSpec) {
				t.Errorf("error = %v", err)
			}
			if len(e.access.starts) != 0 || len(e.platform.launches) != 0 || e.platform.validations() != 0 {
				t.Error("something was asked for")
			}
		})
	}
}

// Without a network there is no grant, token, bootstrap, trust file or proxy
// variable.
func TestNoNetwork(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.binaries.before = func() error { return errStep } // it is not asked for a binary
	r := e.runner(t, workload.WithProfile(isolation.Profile{
		Waive: map[isolation.Guarantee]string{isolation.NoRouting: "a waiver of a gateway guarantee does no harm"},
	}))
	s := isolatedSpec()
	s.Command, s.Env = []string{"make"}, map[string]string{"A": "b"}
	s.WorkDir, s.User, s.ReadOnly = "/src", "nobody", true
	s.Isolation.Require = []isolation.Guarantee{isolation.NoHost}
	w := start(t, r, s)

	l := e.platform.launch(t)
	want := isolation.Launch{
		ID: w.ID(), Generation: w.Generation(), Image: s.Image,
		Command: s.Command, Env: s.Env, WorkDir: s.WorkDir, User: s.User, ReadOnly: true, Profile: l.Profile,
	}
	if !reflect.DeepEqual(l, want) {
		t.Errorf("launch = %+v", l)
	}
	if !w.Report().NoNetwork {
		t.Error("the report says that there is a network")
	}
	if err := w.Revoke(t.Context()); err != nil || w.RevokeError() != nil {
		t.Errorf("Revoke = %v, %v", err, w.RevokeError())
	}
	if err := w.Close(t.Context()); err != nil {
		t.Errorf("Close = %v", err)
	}
	if len(e.access.starts) != 0 || e.events.count("revoke") != 0 {
		t.Error("the Access was asked")
	}
	e.nothingLeft(t)
}

// An exit without a network has nothing to revoke.
func TestNoNetworkExit(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	w := start(t, e.runner(t), isolatedSpec())
	if err := e.platform.Exit(w.ID(), w.Generation(), 3); err != nil {
		t.Fatal(err)
	}
	if code, err := w.Wait(t.Context()); code != 3 || err != nil {
		t.Errorf("Wait = %d, %v", code, err)
	}
	if err := w.Close(t.Context()); err != nil {
		t.Errorf("Close = %v", err)
	}
}

// A report that does not fit what was asked for is refused, and the instance is
// removed, also when the platform did not refuse it itself.
func TestReportIsChecked(t *testing.T) {
	t.Parallel()
	gatewayFinding := func(r *isolation.Report) {
		r.Findings = append(r.Findings, isolation.Finding{
			Guarantee: isolation.GatewayReachable, Level: isolation.Enforced,
			Evidence: []isolation.Evidence{isolation.ByProbe},
		})
	}
	missing := func(r *isolation.Report) { r.Findings = r.Findings[1:] }
	tests := []struct {
		name   string
		mode   workload.NetworkMode
		change func(*isolation.Report)
	}{
		{"a network instead of none", workload.NoNetwork, func(r *isolation.Report) { r.NoNetwork = false }},
		{"a network instead of none, with the gateway's findings", workload.NoNetwork, func(r *isolation.Report) {
			r.NoNetwork = false
			for _, g := range []isolation.Guarantee{isolation.GatewayReachable, isolation.ArrivalIdentity, isolation.NoRouting} {
				r.Findings = append(r.Findings, isolation.Finding{
					Guarantee: g, Level: isolation.Enforced, Evidence: []isolation.Evidence{isolation.ByProbe},
				})
			}
		}},
		{"none instead of the gateway", workload.GatewayOnly, func(r *isolation.Report) {
			r.NoNetwork = true
			r.Findings = slices.DeleteFunc(r.Findings, func(f isolation.Finding) bool {
				return strings.HasPrefix(string(f.Guarantee), "gateway.")
			})
		}},
		{"a gateway finding without a network", workload.NoNetwork, gatewayFinding},
		{"a missing finding without a network", workload.NoNetwork, missing},
		{"a missing finding with the gateway", workload.GatewayOnly, missing},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.platform.alter = tt.change
			s := spec()
			s.Isolation.Network = tt.mode
			r := e.runner(t)
			_, err := r.Start(t.Context(), s)
			if _, ok := errors.AsType[*isolation.RefusedError](err); !ok {
				t.Fatalf("error = %v", err)
			}
			e.nothingLeft(t)
			if e.events.count("close") != 1 || e.platform.starts.Load() != 0 {
				t.Errorf("events = %v", e.events.all())
			}
			wantRevocations := 1
			if tt.mode == workload.NoNetwork {
				wantRevocations = 0
			}
			if n := e.events.count("revoke"); n != wantRevocations {
				t.Errorf("%d revocations", n)
			}
			// What passed the preflight is not trusted any more.
			e.platform.alter = nil
			before := e.platform.validations()
			start(t, r, s)
			if e.platform.validations() != before+1 {
				t.Error("the preflight was not repeated")
			}
		})
	}
}

// The profile that a platform changes is not the one its report is checked
// against.
func TestReportIsCheckedAgainstTheRunnersProfile(t *testing.T) {
	t.Parallel()
	for mode, guarantee := range map[workload.NetworkMode]isolation.Guarantee{
		workload.GatewayOnly: isolation.GatewayReachable,
		workload.NoNetwork:   isolation.NoMetadata,
	} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.platform.meddle = func(l isolation.Launch) {
				l.Profile.Waive[guarantee] = "the platform's own"
			}
			e.platform.alter = func(r *isolation.Report) {
				r.Findings = slices.DeleteFunc(r.Findings, func(f isolation.Finding) bool {
					return f.Guarantee == guarantee
				})
			}
			r := e.runner(t, workload.WithProfile(isolation.Profile{
				Waive: map[isolation.Guarantee]string{isolation.NoHost: "reason"},
			}))
			s := spec()
			s.Isolation.Network = mode
			if _, err := r.Start(t.Context(), s); !errors.Is(err, isolation.ErrRefused) {
				t.Fatalf("error = %v", err)
			}
		})
	}
}

// A check of one mode says nothing about the other.
func TestPreflightByMode(t *testing.T) {
	t.Parallel()
	for name, order := range map[string][]workload.NetworkMode{
		"gateway first": {workload.GatewayOnly, workload.NoNetwork},
		"none first":    {workload.NoNetwork, workload.GatewayOnly},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			r := e.runner(t)
			for range 2 {
				for _, mode := range order {
					s := spec()
					s.Isolation.Network = mode
					start(t, r, s)
				}
			}
			want := []workload.NetworkMode{order[0], order[1]}
			if got := e.platform.validatedModes(); !slices.Equal(got, want) {
				t.Errorf("preflights = %v, want %v", got, want)
			}
		})
	}
}

// Validate remembers the mode it checked, and a failed check forgets that one
// only.
func TestValidateByMode(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	r := e.runner(t)
	report, err := r.Validate(t.Context(), isolatedSpec())
	if err != nil || !report.NoNetwork {
		t.Fatalf("Validate = %+v, %v", report, err)
	}
	start(t, r, isolatedSpec())
	start(t, r, spec())
	e.platform.validate = func() error { return errStep }
	if _, err := r.Validate(t.Context(), spec()); !errors.Is(err, errStep) {
		t.Fatalf("error = %v", err)
	}
	e.platform.validate = nil
	start(t, r, isolatedSpec())
	want := []workload.NetworkMode{workload.NoNetwork, workload.GatewayOnly, workload.GatewayOnly}
	if got := e.platform.validatedModes(); !slices.Equal(got, want) {
		t.Errorf("checks = %v, want %v", got, want)
	}
}

func TestNoNetworkFailures(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"validate.probe", "prepare.files", "start.process"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			defer e.platform.Fail(step)()
			if w, err := e.runner(t).Start(t.Context(), isolatedSpec()); err == nil {
				t.Fatalf("started %v", w)
			}
			e.nothingLeft(t)
		})
	}
}

// What a PrepareNoNetwork that panicked left is swept.
func TestNoNetworkPrepareSweptAfterPanic(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.platform.prepared = func() error { panic(errStep) }
	_, panicked, _ := startRecovering(t.Context(), e.runner(t), isolatedSpec())
	if panicked == nil {
		t.Fatal("no panic")
	}
	e.nothingLeft(t)
}

// The report of the instance is checked against what this workload demands,
// not against what the Runner waives for others.
func TestReportIsCheckedAgainstTheNarrowedProfile(t *testing.T) {
	t.Parallel()
	for _, mode := range []workload.NetworkMode{workload.GatewayOnly, workload.NoNetwork} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.platform.alter = func(r *isolation.Report) {
				r.Findings = slices.DeleteFunc(r.Findings, func(f isolation.Finding) bool {
					return f.Guarantee == isolation.NoHost
				})
			}
			r := e.runner(t, workload.WithProfile(isolation.Profile{
				Waive: map[isolation.Guarantee]string{isolation.NoHost: "reason"},
			}))
			s := spec()
			s.Isolation.Network = mode
			start(t, r, s) // the waiver covers what the report lacks
			s.Isolation.Require = []isolation.Guarantee{isolation.NoHost}
			if _, err := r.Start(t.Context(), s); !errors.Is(err, isolation.ErrRefused) {
				t.Fatalf("error = %v", err)
			}
			if n := e.platform.starts.Load(); n != 1 {
				t.Errorf("%d instances started", n)
			}
		})
	}
}

// A platform whose check answers for the other mode is not believed, and the
// check is not remembered as passed.
func TestValidationOfTheWrongMode(t *testing.T) {
	t.Parallel()
	for _, mode := range []workload.NetworkMode{workload.GatewayOnly, workload.NoNetwork} {
		t.Run(string(mode), func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			wrong := func(r *isolation.Report) { r.NoNetwork = !r.NoNetwork }
			r := e.runner(t)
			s := spec()
			s.Isolation.Network = mode
			refused := func(call string, err error) {
				t.Helper()
				if _, ok := errors.AsType[*isolation.RefusedError](err); !ok {
					t.Errorf("%s = %v", call, err)
				}
			}

			e.platform.misreport = wrong
			_, err := r.Start(t.Context(), s)
			refused("Start", err)
			if len(e.access.starts) != 0 || len(e.platform.launches) != 0 {
				t.Error("something was asked for")
			}
			e.platform.misreport = nil
			start(t, r, s) // checks again
			e.platform.misreport = wrong
			_, err = r.Validate(t.Context(), s)
			refused("Validate", err)
			e.platform.misreport = nil
			start(t, r, s) // what had passed is forgotten
			if n := e.platform.validations(); n != 4 {
				t.Errorf("%d checks, want 4", n)
			}
		})
	}
}

func TestExtraPorts(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		gateway workload.Gateway
		granted []uint16
		want    []uint16
	}{
		{"one", workload.Gateway{Ports: []uint16{8443}}, []uint16{8443}, []uint16{80, 443, 3128, 8443}},
		{"the proxy's", workload.Gateway{Ports: []uint16{3128, 22}}, []uint16{22, 3128}, []uint16{80, 443, 3128, 22}},
		{"proxy only", workload.Gateway{NoTransparent: true, Ports: []uint16{8443}}, []uint16{8443}, []uint16{3128, 8443}},
		{"more granted", workload.Gateway{Ports: []uint16{22}}, []uint16{22, 23}, []uint16{80, 443, 3128, 22}},
		{"none asked for", workload.Gateway{}, []uint16{23}, []uint16{80, 443, 3128}},
		{"an empty list", workload.Gateway{Ports: []uint16{}}, nil, []uint16{80, 443, 3128}},
		{"without a proxy", workload.Gateway{NoProxy: true, Ports: []uint16{8443}}, []uint16{8443}, []uint16{80, 443, 8443}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.access.grant.Ports = tt.granted
			s := spec()
			s.Gateway = tt.gateway
			start(t, e.runner(t), s)
			if got := e.platform.launch(t).Ports; !slices.Equal(got, tt.want) {
				t.Errorf("ports = %v, want %v", got, tt.want)
			}
		})
	}
}

// A port that the Access does not confirm, as one from before the field does
// not, is never opened.
func TestPortNotConfirmed(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		gateway workload.Gateway
		granted []uint16
	}{
		{"none", workload.Gateway{}, nil},
		{"one of two", workload.Gateway{}, []uint16{8443}},
		{"without a proxy", workload.Gateway{NoProxy: true}, nil},
		{"without transparent access", workload.Gateway{NoTransparent: true}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.access.grant.Ports = tt.granted
			s := spec()
			s.Gateway = tt.gateway
			s.Gateway.Ports = []uint16{8443, 22}
			if _, err := e.runner(t).Start(t.Context(), s); !errors.Is(err, workload.ErrInvalidGrant) {
				t.Fatalf("error = %v", err)
			}
			if e.events.count("revoke") != 1 || len(e.platform.launches) != 0 {
				t.Errorf("events = %v, %d launches", e.events.all(), len(e.platform.launches))
			}
		})
	}
}

func TestBadPorts(t *testing.T) {
	t.Parallel()
	for name, ports := range map[string][]uint16{
		"0": {0}, "53": {53}, "80": {80}, "443": {443}, "twice": {22, 8443, 22},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.access.grant.Ports = ports
			s := spec()
			s.Gateway.Ports = ports
			if _, err := e.runner(t).Start(t.Context(), s); !errors.Is(err, workload.ErrInvalidSpec) {
				t.Errorf("error = %v", err)
			}
			if len(e.access.starts) != 0 {
				t.Error("the Access was asked")
			}
		})
	}
}

// What the Access does to its copy of the Spec opens nothing.
func TestPortsAreCopied(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := spec()
	s.Gateway.Ports = []uint16{8443}
	r, err := workload.New(e.platform, e.binaries, accessFunc(func(ctx context.Context, st workload.Start) (workload.Grant, error) {
		st.Spec.Gateway.Ports[0] = 22
		g, err := e.access.Grant(ctx, st)
		g.Ports = []uint16{22, 8443}
		return g, err
	}))
	if err != nil {
		t.Fatal(err)
	}
	start(t, r, s)
	if got := e.platform.launch(t).Ports; !slices.Equal(got, []uint16{80, 443, 3128, 8443}) {
		t.Errorf("ports = %v", got)
	}
}

// notify tells about each write.
type notify chan string

func (n notify) Write(p []byte) (int, error) {
	n <- string(p)
	return len(p), nil
}

func TestFollowLogs(t *testing.T) {
	t.Parallel()
	for _, s := range []workload.Spec{spec(), isolatedSpec()} {
		t.Run(string(s.Isolation.Network), func(t *testing.T) {
			t.Parallel()
			fake := isolationtest.NewFake()
			e := newEnv(t)
			r, err := workload.New(fake, e.binaries, e.access)
			if err != nil {
				t.Fatal(err)
			}
			w := start(t, r, s)
			var follower isolation.LogFollower = w
			out, done := make(notify), make(chan error, 1)
			var errOut bytes.Buffer
			go func() { done <- follower.FollowLogs(t.Context(), out, &errOut) }()
			for _, line := range []string{"one", "two"} {
				if err := fake.Write(w.ID(), w.Generation(), line, ""); err != nil {
					t.Fatal(err)
				}
				if got := <-out; got != line {
					t.Errorf("followed %q, want %q", got, line)
				}
			}
			if err := fake.Exit(w.ID(), w.Generation(), 0); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Errorf("FollowLogs = %v", err)
			}

			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			if err := w.FollowLogs(ctx, io.Discard, io.Discard); !errors.Is(err, context.Canceled) {
				t.Errorf("FollowLogs = %v", err)
			}
		})
	}
}

func TestFollowLogsUnsupported(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	r, err := workload.New(e.platform.Basic(), e.binaries, e.access)
	if err != nil {
		t.Fatal(err)
	}
	w := start(t, r, spec())
	err = w.FollowLogs(t.Context(), io.Discard, io.Discard)
	if !errors.Is(err, workload.ErrUnsupported) || errors.Is(err, workload.ErrInvalidSpec) {
		t.Errorf("error = %v", err)
	}
}

// failingWriter fails with what it is given to write, such as a token.
type failingWriter struct{ message string }

func (f failingWriter) Write([]byte) (int, error) { return 0, errors.New(f.message) }

func TestFollowLogsHidesTheToken(t *testing.T) {
	t.Parallel()
	fake := isolationtest.NewFake()
	e := newEnv(t)
	r, err := workload.New(fake, e.binaries, e.access)
	if err != nil {
		t.Fatal(err)
	}
	w := start(t, r, spec())
	if err := fake.Write(w.ID(), w.Generation(), "x", ""); err != nil {
		t.Fatal(err)
	}
	err = w.FollowLogs(t.Context(), failingWriter{"cannot write with " + testToken}, io.Discard)
	if err == nil || strings.Contains(err.Error(), testToken) {
		t.Errorf("error = %v", err)
	}
}
