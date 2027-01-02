package workload_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/pki/trust"
	workload "github.com/aurimasniekis/go-x/workload/core"
	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/isolationtest"
)

// TestStartFails fails each step of a start once with an error, a panic and a
// context that ends. The bubble of synctest fails the test when a goroutine is
// left.
func TestStartFails(t *testing.T) {
	t.Parallel()
	// A step is set up with what happens in it.
	steps := []struct {
		name    string
		granted bool // a grant exists when the step runs
		set     func(e *env, happen func() error)
	}{
		{"preflight", false, func(e *env, happen func() error) { e.platform.validate = happen }},
		{"grant", true, func(e *env, happen func() error) { e.access.before = happen }},
		{"binary", true, func(e *env, happen func() error) { e.binaries.before = happen }},
		{"prepare", true, func(e *env, happen func() error) { e.platform.prepared = happen }},
		{"start", true, func(e *env, happen func() error) { e.platform.started = happen }},
	}
	for _, step := range steps {
		for _, mode := range []string{"error", "panic", "cancel"} {
			t.Run(step.name+"/"+mode, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					e := newEnv(t)
					ctx, cancel := context.WithCancel(t.Context())
					defer cancel()
					step.set(e, func() error {
						switch mode {
						case "panic":
							panic(errStep)
						case "cancel":
							cancel()
							return nil
						}
						return errStep
					})
					r := e.runner(t)
					w, panicked, err := startRecovering(ctx, r, spec())
					if w != nil {
						t.Fatal("got a workload")
					}
					switch mode {
					case "error":
						if !errors.Is(err, errStep) {
							t.Errorf("error = %v", err)
						}
					case "panic":
						if panicked != errStep { //nolint:errorlint // the very value has to come through
							t.Errorf("panic = %v", panicked)
						}
					case "cancel":
						if !errors.Is(err, context.Canceled) {
							t.Errorf("error = %v", err)
						}
					}
					// A grant that panicked returned nothing to revoke.
					want := 0
					if step.granted && (step.name != "grant" || mode != "panic") {
						want = 1
					}
					if got := e.events.count("revoke"); got != want {
						t.Errorf("%d revocations, want %d", got, want)
					}
					e.nothingLeft(t)
					if all := e.events.all(); slices.Index(all, "close") >= 0 && mode != "error" &&
						slices.Index(all, "revoke") > slices.Index(all, "close") {
						t.Errorf("removed before revoking: %v", all)
					}
					if n, err := r.Sweep(t.Context(), func(string, int64) bool { return false }); n != 0 || err != nil {
						t.Errorf("Sweep = %d, %v", n, err)
					}
				})
			})
		}
	}
}

func startRecovering(ctx context.Context, r *workload.Runner, s workload.Spec) (w *workload.Workload, panicked any, err error) {
	defer func() { panicked = recover() }()
	w, err = r.Start(ctx, s)
	return w, nil, err
}

// Each step of the platform itself fails once.
func TestStartFailsInThePlatform(t *testing.T) {
	t.Parallel()
	for _, step := range []string{
		"validate.network", "validate.probe", "prepare.network", "prepare.files", "prepare.holder",
		"prepare.probe", "start.process",
	} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e := newEnv(t)
				e.platform.Fail(step)
				if _, err := e.runner(t).Start(t.Context(), spec()); err == nil {
					t.Fatal("no error")
				}
				want := 1
				if strings.HasPrefix(step, "validate.") {
					want = 0
				}
				if got := e.events.count("revoke"); got != want {
					t.Errorf("%d revocations, want %d", got, want)
				}
				e.nothingLeft(t)
			})
		})
	}
}

func TestImageAloneIsStrictest(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	w := start(t, e.runner(t), spec())
	l := e.platform.launch(t)
	if !reflect.DeepEqual(l.Profile, isolation.Profile{}) {
		t.Errorf("profile = %+v, want the zero one", l.Profile)
	}
	if !slices.Equal(l.Ports, []uint16{80, 443, 3128}) || !l.DNS || l.Command != nil || l.Env != nil {
		t.Errorf("launch = ports %v, DNS %v, command %v, env %v", l.Ports, l.DNS, l.Command, l.Env)
	}
	if !strings.HasPrefix(w.ID(), "wl-") || l.ID != w.ID() || l.Generation != w.Generation() || l.Generation <= 0 {
		t.Errorf("ID %q generation %d, launch %q %d", w.ID(), w.Generation(), l.ID, l.Generation)
	}
	s := e.access.specs[0]
	if s.ID != w.ID() || s.Isolation.Network != workload.GatewayOnly || s.Gateway.TLS != workload.TLSRequired {
		t.Errorf("the Access got ID %q, network %q, TLS %q", s.ID, s.Isolation.Network, s.Gateway.TLS)
	}
}

// A platform that cannot enforce a guarantee refuses an image alone, and the
// caller sees isolation's own error.
func TestRefusal(t *testing.T) {
	t.Parallel()
	partial := func(r *isolation.Report) {
		for i := range r.Findings {
			if r.Findings[i].Guarantee == isolation.NoHost {
				r.Findings[i].Level, r.Findings[i].Remedy = isolation.Partial, "set rp_filter"
			}
		}
	}
	waived := workload.WithProfile(isolation.Profile{Waive: map[isolation.Guarantee]string{
		isolation.NoHost: "rp_filter is set on our hosts",
	}})
	tests := []struct {
		name    string
		opts    []workload.Option
		require []isolation.Guarantee
		refused bool
	}{
		{"no waiver", nil, nil, true},
		{"waived by the runner", []workload.Option{waived}, nil, false},
		{"required by the spec", []workload.Option{waived}, []isolation.Guarantee{isolation.NoHost}, true},
		{"another required by the spec", []workload.Option{waived}, []isolation.Guarantee{isolation.NoVsock}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.platform.degrade = partial
			r := e.runner(t, tt.opts...)
			s := spec()
			s.Isolation.Require = tt.require
			report, verr := r.Validate(t.Context(), s)
			w, err := r.Start(t.Context(), s)
			if err == nil {
				t.Cleanup(func() { _ = w.Close(context.Background()) })
			}
			if !tt.refused {
				if err != nil || verr != nil || len(w.Report().Waivers) != 1 {
					t.Fatalf("Start = %v, Validate = %v", err, verr)
				}
				return
			}
			for _, err := range []error{err, verr} {
				refused, ok := errors.AsType[*isolation.RefusedError](err)
				if !ok || !errors.Is(err, isolation.ErrRefused) {
					t.Fatalf("error = %v", err)
				}
				p := refused.Problems[0]
				if p.Guarantee != isolation.NoHost || p.Reason == "" || p.Remedy != "set rp_filter" {
					t.Errorf("problem = %+v", p)
				}
			}
			if len(report.Findings) == 0 {
				t.Error("Validate gave no report")
			}
			// The preflight refused: nothing was granted.
			if n := e.events.count("revoke"); n != 0 || len(e.access.specs) != 0 {
				t.Errorf("%d revocations, %d grants", n, len(e.access.specs))
			}
		})
	}
}

// A refusal that only the real objects show, after the preflight passed.
func TestRefusalAtPrepare(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	refusal := &isolation.RefusedError{Platform: "test", Problems: []isolation.Problem{{Guarantee: isolation.NoRouting}}}
	e.platform.prepared = func() error { return refusal }
	r := e.runner(t)
	for range 2 {
		_, err := r.Start(t.Context(), spec())
		if got, ok := errors.AsType[*isolation.RefusedError](err); !ok || got != refusal {
			t.Fatalf("error = %v", err)
		}
	}
	if n := e.platform.validations(); n != 2 {
		t.Errorf("%d preflights, want one again after a refusal", n)
	}
	if n := e.events.count("revoke"); n != 2 {
		t.Errorf("%d revocations", n)
	}
}

func TestSpecProfile(t *testing.T) {
	t.Parallel()
	base := isolation.Profile{Waive: map[isolation.Guarantee]string{
		isolation.NoHost: "reason one", isolation.NoVsock: "reason two",
	}}
	waive := func(g isolation.Guarantee) isolation.Profile {
		return isolation.Profile{Waive: map[isolation.Guarantee]string{g: "the author's reason"}}
	}
	states := func(s ...isolation.Support) isolation.Profile { return isolation.Profile{AllowStates: s} }
	tests := []struct {
		name      string
		isolation workload.Isolation
		want      isolation.Profile
		err       error
	}{
		{"zero", workload.Isolation{}, base, nil},
		{"lists one waiver: the whole list", workload.Isolation{Profile: waive(isolation.NoHost)}, isolation.Profile{
			Waive: map[isolation.Guarantee]string{isolation.NoHost: "reason one"},
		}, nil},
		{"lists no waiver", workload.Isolation{Profile: isolation.Profile{
			Waive: map[isolation.Guarantee]string{},
		}}, isolation.Profile{}, nil},
		{"lists one and requires it", workload.Isolation{
			Profile: waive(isolation.NoHost), Require: []isolation.Guarantee{isolation.NoHost},
		}, isolation.Profile{}, nil},
		{"adds a waiver", workload.Isolation{Profile: waive(isolation.NoRouting)}, isolation.Profile{}, workload.ErrWidens},
		{"requires one", workload.Isolation{Require: []isolation.Guarantee{isolation.NoHost}}, isolation.Profile{
			Waive: map[isolation.Guarantee]string{isolation.NoVsock: "reason two"},
		}, nil},
		{"requires all", workload.Isolation{Require: isolation.Guarantees()}, isolation.Profile{}, nil},
		{"requires an unknown one", workload.Isolation{Require: []isolation.Guarantee{"network.no_hots"}}, isolation.Profile{}, workload.ErrInvalidSpec},
		{"fewer states", workload.Isolation{Profile: states(isolation.Unverified)}, isolation.Profile{
			Waive: base.Waive, AllowStates: []isolation.Support{isolation.Unverified},
		}, nil},
		{"more states", workload.Isolation{Profile: states(isolation.Experimental)}, isolation.Profile{}, workload.ErrWidens},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			r := e.runner(t, workload.WithProfile(base))
			s := spec()
			s.Isolation = tt.isolation
			w, err := r.Start(t.Context(), s)
			if tt.err != nil {
				if !errors.Is(err, tt.err) || !errors.Is(err, workload.ErrInvalidSpec) {
					t.Fatalf("error = %v", err)
				}
				if len(e.access.specs) != 0 || e.platform.validations() != 0 {
					t.Error("it went on")
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = w.Close(context.Background()) })
			if got := e.platform.launch(t).Profile; !reflect.DeepEqual(got, tt.want) {
				t.Errorf("profile = %+v, want %+v", got, tt.want)
			}
		})
	}
}

// The profile of a Runner does not change with the map it was made from, or
// with what a platform does to the one it gets.
func TestProfileIsCopied(t *testing.T) {
	t.Parallel()
	mine := map[isolation.Guarantee]string{isolation.NoHost: "reason"}
	e := newEnv(t)
	r := e.runner(t, workload.WithProfile(isolation.Profile{Waive: mine}))
	mine[isolation.NoRouting] = "added later"
	start(t, r, spec())
	got := e.platform.launch(t).Profile.Waive
	if len(got) != 1 {
		t.Fatalf("waivers = %v", got)
	}
	got[isolation.NoRouting] = "added by the platform"
	start(t, r, spec())
	if w := e.platform.launches[1].Profile.Waive; len(w) != 1 {
		t.Errorf("waivers = %v", w)
	}
}

func TestUnknownNamesRefuse(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		change func(*workload.Spec)
		want   []error
	}{
		{"no image", func(s *workload.Spec) { s.Image = "" }, []error{workload.ErrInvalidSpec}},
		{"network mode", func(s *workload.Spec) { s.Isolation.Network = "open" }, []error{workload.ErrInvalidSpec}},
		{"no network", func(s *workload.Spec) { s.Isolation.Network = workload.NoNetwork }, []error{workload.ErrInvalidSpec, workload.ErrUnsupported}},
		{"TLS mode", func(s *workload.Spec) { s.Gateway.TLS = "passthrough" }, []error{workload.ErrInvalidSpec}},
		{"nothing to reach", func(s *workload.Spec) { s.Gateway.NoTransparent, s.Gateway.NoProxy = true, true }, []error{workload.ErrInvalidSpec}},
		{"proxy without names", func(s *workload.Spec) { s.Gateway.NoTransparent, s.Gateway.NoDNS = true, true }, []error{workload.ErrInvalidSpec}},
		{"long ID", func(s *workload.Spec) { s.ID = strings.Repeat("a", 129) }, []error{workload.ErrInvalidSpec}},
		{"control character in the ID", func(s *workload.Spec) { s.ID = "a\nb" }, []error{workload.ErrInvalidSpec}},
		{"ID that is not UTF-8", func(s *workload.Spec) { s.ID = "a\xff" }, []error{workload.ErrInvalidSpec}},
		{"control character in the tenant", func(s *workload.Spec) { s.Tenant = "a\nb" }, []error{workload.ErrInvalidSpec}},
		{"tenant that is not UTF-8", func(s *workload.Spec) { s.Tenant = "a\xff" }, []error{workload.ErrInvalidSpec}},
		{"control character in a label name", func(s *workload.Spec) { s.Labels = map[string]string{"a\x00": ""} }, []error{workload.ErrInvalidSpec}},
		{"label that is not UTF-8", func(s *workload.Spec) { s.Labels = map[string]string{"a": "\xff"} }, []error{workload.ErrInvalidSpec}},
		{"generation", func(s *workload.Spec) { s.Generation = 7 }, []error{workload.ErrInvalidSpec}},
		{"policy", func(s *workload.Spec) { s.Policies = []string{"registry", "everything"} }, []error{workload.ErrUnknownPolicy}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			s := spec()
			tt.change(&s)
			_, err := e.runner(t).Start(t.Context(), s)
			for _, want := range tt.want {
				if !errors.Is(err, want) {
					t.Errorf("error = %v, want %v", err, want)
				}
			}
			if len(e.platform.launches) != 0 {
				t.Error("something was prepared")
			}
		})
	}
}

func TestInvalidGrant(t *testing.T) {
	t.Parallel()
	proxy := func(u string) func(*workload.Grant) {
		return func(g *workload.Grant) { g.ProxyURL = u }
	}
	tests := []struct {
		name   string
		change func(*workload.Grant)
		spec   workload.Gateway
	}{
		{name: "no token", change: func(g *workload.Grant) { g.Token = "" }},
		{name: "no token and no proxy", change: func(g *workload.Grant) { g.Token, g.ProxyURL = "", "" }},
		{name: "token with a line break", change: func(g *workload.Grant) { g.Token += "\n" }},
		{name: "expired and not renewable", change: func(g *workload.Grant) { g.Expires = time.Unix(1, 0) }},
		{name: "no roots", change: func(g *workload.Grant) { g.Roots = trust.Bundle{} }},
		{name: "unparsable", change: proxy("http://[::1")},
		{name: "scheme", change: proxy("socks5://proxy:1080")},
		{name: "no host", change: proxy("http://:3128")},
		{name: "user", change: proxy("http://user:password@proxy:3128")},
		{name: "path", change: proxy("http://proxy:3128/secret")},
		{name: "query", change: proxy("http://proxy:3128?key=1")},
		{name: "empty query", change: proxy("http://proxy:3128?")},
		{name: "fragment", change: proxy("http://proxy:3128#key")},
		{name: "token in the host", change: proxy("http://" + testToken + ":3128")},
		{name: "port 0", change: proxy("http://proxy:0")},
		{name: "port 53", change: proxy("http://proxy:53")},
		{name: "port too large", change: proxy("http://proxy:70000")},
		{name: "name without DNS", change: func(*workload.Grant) {}, spec: workload.Gateway{NoDNS: true}},
		{name: "no proxy for a proxy-only spec", change: proxy(""), spec: workload.Gateway{NoTransparent: true}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			tt.change(&e.access.grant)
			s := spec()
			s.Gateway = tt.spec
			_, err := e.runner(t).Start(t.Context(), s)
			if !errors.Is(err, workload.ErrInvalidGrant) {
				t.Fatalf("error = %v", err)
			}
			for _, secret := range []string{testToken, "password", "secret"} {
				if strings.Contains(err.Error(), secret) {
					t.Errorf("error quotes the grant: %v", err)
				}
			}
			if n := e.events.count("revoke"); n != 1 || len(e.platform.launches) != 0 {
				t.Errorf("%d revocations, %d launches", n, len(e.platform.launches))
			}
		})
	}
}

// A grant that cannot be revoked is not used.
func TestGrantWithoutRevoke(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	r, err := workload.New(e.platform, e.binaries, accessFunc(func(context.Context, workload.Spec) (workload.Grant, error) {
		return workload.Grant{Token: testToken, Roots: e.access.grant.Roots}, nil
	}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := r.Start(t.Context(), spec()); !errors.Is(err, workload.ErrInvalidGrant) {
		t.Fatalf("error = %v", err)
	}
}

type accessFunc func(context.Context, workload.Spec) (workload.Grant, error)

func (f accessFunc) Grant(ctx context.Context, s workload.Spec) (workload.Grant, error) {
	return f(ctx, s)
}

func TestGateway(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		gateway workload.Gateway
		proxy   string
		ports   []uint16
		dns     bool
		env     string // HTTPS_PROXY in the configuration
	}{
		{"all", workload.Gateway{}, "http://proxy.internal:3128", []uint16{80, 443, 3128}, true, "http://proxy.internal:3128"},
		{"no proxy granted", workload.Gateway{}, "", []uint16{80, 443}, true, ""},
		{"default port", workload.Gateway{}, "https://proxy.internal/", []uint16{80, 443}, true, "https://proxy.internal"},
		{"proxy only", workload.Gateway{NoTransparent: true}, "http://proxy.internal:3128", []uint16{3128}, true, "http://proxy.internal:3128"},
		{"no proxy", workload.Gateway{NoProxy: true}, "http://proxy.internal:3128", []uint16{80, 443}, true, ""},
		{"no DNS", workload.Gateway{NoDNS: true}, "http://192.0.2.1:3128", []uint16{80, 443, 3128}, false, "http://192.0.2.1:3128"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.access.grant.ProxyURL = tt.proxy
			s := spec()
			s.Gateway = tt.gateway
			start(t, e.runner(t), s)
			l := e.platform.launch(t)
			if !slices.Equal(l.Ports, tt.ports) || l.DNS != tt.dns {
				t.Errorf("ports %v, DNS %v", l.Ports, l.DNS)
			}
			config := configuration(t, l)
			for _, name := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
				if config.Env[name] != tt.env {
					t.Errorf("%s = %q, want %q", name, config.Env[name], tt.env)
				}
			}
			if (config.Env["NO_PROXY"] != "") != (tt.env != "") || len(config.Force) != 0 {
				t.Errorf("configuration = %+v", config)
			}
		})
	}
}

type document struct {
	Protocol int               `json:"protocol"`
	Env      map[string]string `json:"env"`
	Force    map[string]string `json:"force"`
	TrustDir string            `json:"trust_dir"`
}

func files(tb testing.TB, l isolation.Launch) map[string][]byte {
	tb.Helper()
	all := map[string][]byte{}
	for _, in := range l.Inject {
		all[in.Path] = content(tb, in)
	}
	return all
}

func configuration(tb testing.TB, l isolation.Launch) document {
	tb.Helper()
	var d document
	if err := json.Unmarshal(files(tb, l)["/run/bootstrap/config.json"], &d); err != nil {
		tb.Fatal(err)
	}
	return d
}

func TestFiles(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	public := newRoot(t, "public")
	s := workload.Spec{
		Image: isolationtest.FakeImage, Command: []string{"curl", "https://example.com"},
		Env: map[string]string{"A": "1"}, WorkDir: "/work", User: "65534", ReadOnly: true,
	}
	start(t, e.runner(t, workload.WithPublicRoots(public)), s)
	l := e.platform.launch(t)
	if !slices.Equal(l.Command, s.Command) || !maps.Equal(l.Env, s.Env) || l.WorkDir != "/work" || l.User != "65534" || !l.ReadOnly {
		t.Errorf("launch = %+v", l.Command)
	}
	if want := []string{"/run/bootstrap/bin", "exec", "--"}; !slices.Equal(l.Wrap, want) {
		t.Errorf("wrap = %v", l.Wrap)
	}
	got := files(t, l)
	managed := e.access.grant.Roots
	full := public.With(managed)
	store, err := full.PKCS12()
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][]byte{
		"/run/bootstrap/bin":             helperContent,
		"/run/bootstrap/trust/full.pem":  full.PEM(),
		"/run/bootstrap/trust/extra.pem": managed.PEM(),
		"/run/bootstrap/trust/trust.p12": store,
	} {
		if !bytes.Equal(got[name], want) {
			t.Errorf("%s = %d bytes, want %d", name, len(got[name]), len(want))
		}
	}
	if d := configuration(t, l); d.TrustDir != "/run/bootstrap/trust" || d.Protocol == 0 {
		t.Errorf("configuration = %+v", d)
	}
	for _, in := range l.Inject {
		if in.Copy || in.Mode&0o222 != 0 {
			t.Errorf("%s can be written", in.Path)
		}
	}
}

// Nothing secret is in what the workload gets, in an error, in a log or in
// what is printed.
func TestNoSecrets(t *testing.T) {
	t.Parallel()
	const renewed = "the-second-token-nobody-may-see"
	e := newEnv(t)
	quote := func() error { return fmt.Errorf("refused %s and %s", testToken, renewed) }
	e.access.grant.Renew = func(context.Context) (string, time.Time, error) { return renewed, time.Time{}, quote() }
	e.access.onRevoke(func(context.Context) error { return quote() })
	var logs bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&logs, nil))
	r := e.runner(t, workload.WithLogger(log))
	s := spec()
	s.Env = map[string]string{"PASSWORD": "env-value-not-for-logs"} //nolint:gosec // G101: made up
	w, err := r.Start(t.Context(), s)
	if err != nil {
		t.Fatal(err)
	}
	l := e.platform.launch(t)

	seen := []string{fmt.Sprint(l.Env), fmt.Sprint(l.Command, l.Wrap, l.Image, l.ID, l.WorkDir, l.User)}
	for name, body := range files(t, l) {
		seen = append(seen, name, string(body))
	}
	// The platform has asked once while it prepared, so this renews.
	_, _, rerr := l.GatewayToken(t.Context())
	cerr := w.Close(t.Context())
	if rerr == nil || !errors.Is(cerr, workload.ErrRevoke) {
		t.Fatalf("renew = %v, close = %v", rerr, cerr)
	}
	grant := e.access.grant
	log.Info("objects", "spec", s, "grant", grant, "workload", w, "runner", r)
	for _, v := range []any{grant, &grant, w, *w, r, *r} {
		seen = append(seen, fmt.Sprintf("%v %+v %#v %s %q %d", v, v, v, v, v, v))
	}
	seen = append(seen, rerr.Error(), cerr.Error(), fmt.Sprintf("%+v %#v", cerr, cerr), logs.String())
	for _, text := range seen {
		for _, secret := range []string{testToken, renewed, "proxy.internal:3128/"} {
			if strings.Contains(text, secret) {
				t.Errorf("%q is in %s", secret, text)
			}
		}
	}
	for _, v := range []any{s, &s} {
		if text := fmt.Sprintf("%v %+v %#v %s", v, v, v, v); strings.Contains(text, "env-value") {
			t.Errorf("a value of Env is in %s", text)
		}
	}
	if strings.Contains(logs.String(), "env-value") || !strings.Contains(logs.String(), "PASSWORD") {
		t.Errorf("logs = %s", logs.String())
	}
}

func TestClose(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		w := start(t, e.runner(t), spec())
		synctest.Wait()
		if err := w.Start(t.Context()); err == nil {
			t.Error("a second Start passed")
		}
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if err := w.Close(ctx); err != nil {
			t.Fatal(err)
		}
		if got := e.events.all(); !slices.Equal(got, []string{"revoke", "close"}) {
			t.Errorf("order = %v", got)
		}
		e.nothingLeft(t)
		if err := w.Close(t.Context()); err != nil {
			t.Errorf("second Close = %v", err)
		}
		if n := e.events.count("revoke"); n != 1 {
			t.Errorf("%d revocations", n)
		}
		if _, _, err := e.platform.launch(t).GatewayToken(t.Context()); err == nil {
			t.Error("a token was handed out after Close")
		}
	})
}

func TestRevocationFails(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		fail func(context.Context) error
		is   error
	}{
		{"error", func(context.Context) error { return errStep }, errStep},
		{"panic", func(context.Context) error { panic(errStep) }, nil},
		{"hangs", func(ctx context.Context) error { <-ctx.Done(); return ctx.Err() }, context.DeadlineExceeded},
		{"ignores its context", func(context.Context) error { time.Sleep(time.Hour); return errStep }, context.DeadlineExceeded},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e := newEnv(t)
				e.access.onRevoke(tt.fail)
				w := start(t, e.runner(t), spec())
				before := time.Now()
				err := w.Close(t.Context())
				if !errors.Is(err, workload.ErrRevoke) || tt.is != nil && !errors.Is(err, tt.is) {
					t.Fatalf("Close = %v", err)
				}
				if d := time.Since(before); d > workload.DefaultRevokeTimeout {
					t.Errorf("Close took %v", d)
				}
				// The removal went on.
				e.nothingLeft(t)
				// The next Close tries again.
				e.access.onRevoke(nil)
				if err := w.Close(t.Context()); err != nil {
					t.Errorf("second Close = %v", err)
				}
				if n := e.events.count("revoke"); n != 2 {
					t.Errorf("%d revocations", n)
				}
				time.Sleep(2 * time.Hour) // lets the call that ignored its context return
			})
		})
	}
}

func TestRevocationFailsInAFailedStart(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.platform.started = func() error { return errStep }
	revocation := errors.New("store is down")
	e.access.onRevoke(func(context.Context) error { return revocation })
	_, err := e.runner(t).Start(t.Context(), spec())
	for _, want := range []error{errStep, workload.ErrRevoke, revocation} {
		if !errors.Is(err, want) {
			t.Errorf("error = %v, want %v", err, want)
		}
	}
	e.nothingLeft(t)
}

// A removal that fails is returned, and a later Close or Sweep finishes it.
func TestRemovalFails(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	r := e.runner(t)
	w := start(t, r, spec())
	if err := e.platform.Disconnect(w.ID(), w.Generation()); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(t.Context()); err == nil || errors.Is(err, workload.ErrRevoke) {
		t.Fatalf("Close = %v", err)
	}
	e.platform.Reconnect(w.ID(), w.Generation())
	if n, err := r.Sweep(t.Context(), func(string, int64) bool { return false }); n != 1 || err != nil {
		t.Fatalf("Sweep = %d, %v", n, err)
	}
	e.nothingLeft(t)
}

// The grant of a workload that ended by itself is revoked without Close.
func TestEndedWorkloadIsRevoked(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		end  func(e *env, w *workload.Workload) error
	}{
		{"exit", func(e *env, w *workload.Workload) error { return e.platform.Exit(w.ID(), w.Generation(), 3) }},
		{"broken", func(e *env, w *workload.Workload) error { return e.platform.Break(w.ID(), w.Generation()) }},
		{"broken, stop unconfirmed", func(e *env, w *workload.Workload) error {
			defer e.platform.Reconnect(w.ID(), w.Generation())
			return e.platform.Disconnect(w.ID(), w.Generation())
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				e := newEnv(t)
				w := start(t, e.runner(t), spec())
				synctest.Wait()
				if n := e.events.count("revoke"); n != 0 {
					t.Fatalf("%d revocations while it runs", n)
				}
				if err := tt.end(e, w); err != nil {
					t.Fatal(err)
				}
				synctest.Wait()
				if got := e.events.all(); !slices.Equal(got, []string{"revoke"}) {
					t.Errorf("events = %v", got)
				}
				if _, err := w.Wait(t.Context()); (err == nil) != (tt.name == "exit") {
					t.Errorf("Wait = %v", err)
				}
				if err := w.Logs(t.Context(), &bytes.Buffer{}, &bytes.Buffer{}); err != nil {
					t.Errorf("Logs = %v", err)
				}
				if err := w.Close(t.Context()); err != nil {
					t.Error(err)
				}
			})
		})
	}
}

func TestRevoke(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		e := newEnv(t)
		w := start(t, e.runner(t), spec())
		if err := w.Revoke(t.Context()); err != nil {
			t.Fatal(err)
		}
		state, err := e.platform.Workload(t.Context(), w.ID(), w.Generation())
		if err != nil || !state.Running {
			t.Errorf("state = %+v, %v", state, err)
		}
		if err := w.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		if n := e.events.count("revoke"); n != 1 {
			t.Errorf("%d revocations", n)
		}
	})
}

func TestRenewal(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	tests := []struct {
		name    string
		expires time.Time
		renew   bool
		want    []string
	}{
		{"first the granted one", now.Add(time.Hour), true, []string{"granted", "renewed", "renewed"}},
		{"expired before it was asked for", now, true, []string{"renewed", "renewed"}},
		{"no expiry", time.Time{}, true, []string{"granted", "renewed"}},
		{"no renewal", now.Add(time.Hour), false, []string{"granted", "granted"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.access.grant.Token, e.access.grant.Expires = "granted", tt.expires
			if tt.renew {
				e.access.grant.Renew = func(context.Context) (string, time.Time, error) {
					return "renewed", now.Add(2 * time.Hour), nil
				}
			}
			// The fake platform does not ask for the token here.
			var source func(context.Context) (string, time.Time, error)
			p := &captured{platform: e.platform, source: &source}
			r, err := workload.New(p, e.binaries, e.access, workload.WithClock(func() time.Time { return now }))
			if err != nil {
				t.Fatal(err)
			}
			w := start(t, r, spec())
			for i, want := range tt.want {
				got, _, err := source(t.Context())
				if err != nil || got != want {
					t.Errorf("call %d = %q, %v, want %q", i, got, err, want)
				}
			}
			_ = w.Close(t.Context())
		})
	}
}

// captured is a platform that keeps the token source and does not use it.
type captured struct {
	*platform
	source *func(context.Context) (string, time.Time, error)
}

func (c *captured) Prepare(ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
	*c.source = l.GatewayToken
	l.GatewayToken = nil
	return c.Fake.Prepare(ctx, l)
}

func TestSweep(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	dead, alive := e.runner(t), e.runner(t)
	// The first Runner stands for a process that ended without closing.
	left, err := dead.Start(t.Context(), workload.Spec{ID: "left", Image: isolationtest.FakeImage})
	if err != nil {
		t.Fatal(err)
	}
	kept := start(t, dead, workload.Spec{ID: "kept", Image: isolationtest.FakeImage})
	mine := start(t, alive, workload.Spec{ID: "mine", Image: isolationtest.FakeImage})
	var asked []string
	n, err := alive.Sweep(t.Context(), func(id string, _ int64) bool {
		asked = append(asked, id)
		return id == "kept"
	})
	slices.Sort(asked)
	if n != 1 || err != nil || !slices.Equal(asked, []string{"kept", "left"}) {
		t.Fatalf("Sweep = %d, %v, asked %v", n, err, asked)
	}
	for _, w := range []*workload.Workload{left, kept, mine} {
		state, err := e.platform.Workload(t.Context(), w.ID(), w.Generation())
		if err != nil || state.Running != (w != left) {
			t.Errorf("%s = %+v, %v", w.ID(), state, err)
		}
	}
	if _, err := alive.Sweep(t.Context(), nil); !errors.Is(err, workload.ErrInvalidOption) {
		t.Errorf("Sweep(nil) = %v", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := alive.Sweep(ctx, func(string, int64) bool { return true }); !errors.Is(err, context.Canceled) {
		t.Errorf("Sweep = %v", err)
	}
	_ = left.Close(t.Context())
}

func TestPreflightIsRemembered(t *testing.T) {
	t.Parallel()
	now := time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	e := newEnv(t)
	waived := isolation.Profile{Waive: map[isolation.Guarantee]string{isolation.NoHost: "reason"}}
	r := e.runner(t, workload.WithProfile(waived), workload.WithClock(func() time.Time { return now }))
	strict := spec()
	strict.Isolation.Require = []isolation.Guarantee{isolation.NoHost}
	for _, step := range []struct {
		name    string
		advance time.Duration
		spec    workload.Spec
		want    int
	}{
		{"first", 0, spec(), 1},
		{"remembered", 9 * time.Minute, spec(), 1},
		{"another profile", 0, strict, 2},
		{"expired", time.Minute, spec(), 3},
		{"the clock went back", -time.Hour, spec(), 4},
	} {
		now = now.Add(step.advance)
		start(t, r, step.spec)
		if got := e.platform.validations(); got != step.want {
			t.Errorf("%s: %d preflights, want %d", step.name, got, step.want)
		}
	}
	every := newEnv(t)
	r = every.runner(t, workload.WithPreflightTTL(0))
	start(t, r, spec())
	start(t, r, spec())
	if got := every.platform.validations(); got != 2 {
		t.Errorf("%d preflights, want 2", got)
	}
}

// Generations grow although the clock does not.
func TestGenerations(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	r := e.runner(t, workload.WithClock(func() time.Time { return time.UnixMilli(1000) }))
	s := spec()
	s.ID = "same"
	a, b := start(t, r, s), start(t, r, s)
	if a.Generation() != 1000 || b.Generation() != 1001 {
		t.Errorf("generations = %d, %d", a.Generation(), b.Generation())
	}
	if got := fmt.Sprint(a); got != `workload.Workload{ID:"same" Generation:1000}` {
		t.Errorf("String = %s", got)
	}
	if got := fmt.Sprint(workload.Workload{}); got != "workload.Workload{}" {
		t.Errorf("String = %s", got)
	}
}

func TestNew(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	reason := func(g isolation.Guarantee, text string) workload.Option {
		return workload.WithProfile(isolation.Profile{Waive: map[isolation.Guarantee]string{g: text}})
	}
	for name, o := range map[string]workload.Option{
		"nil option": nil, "unknown guarantee": reason("network.no_hots", "reason"),
		"no reason": reason(isolation.NoHost, " - "), "no public roots": workload.WithPublicRoots(trust.Bundle{}),
		"negative TTL": workload.WithPreflightTTL(-1), "no revoke timeout": workload.WithRevokeTimeout(0),
		"nil clock": workload.WithClock(nil), "nil logger": workload.WithLogger(nil),
	} {
		if _, err := workload.New(e.platform, e.binaries, e.access, o); !errors.Is(err, workload.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := workload.New(nil, e.binaries, e.access); !errors.Is(err, workload.ErrInvalidOption) {
		t.Error(err)
	}
	if _, err := workload.New(e.platform, nil, e.access); !errors.Is(err, workload.ErrInvalidOption) {
		t.Error(err)
	}
	if _, err := workload.New(e.platform, e.binaries, nil); !errors.Is(err, workload.ErrInvalidOption) {
		t.Error(err)
	}
	if _, err := workload.New(e.platform, e.binaries, e.access, workload.WithRevokeTimeout(time.Second)); err != nil {
		t.Error(err)
	}
}
