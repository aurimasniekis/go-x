package egress_test

import (
	"crypto/x509"
	"io"
	"math/rand/v2"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/gateway/core/gatewaytest"
	"github.com/aurimasniekis/go-x/network/egress"
	policy "github.com/aurimasniekis/go-x/policy/core"
)

// gatewayFor serves a gateway over d in front of an upstream that counts what
// reaches it.
type env struct {
	gateway  *gateway.Gateway
	proxy    *gatewaytest.Server
	up       *gatewaytest.Upstream
	ca       *gatewaytest.CA
	requests atomic.Int64
}

func newEnv(t *testing.T, d gateway.Decider, handler http.HandlerFunc, opts ...gateway.Option) *env {
	t.Helper()
	e := &env{ca: gatewaytest.NewCA(t)}
	e.up = gatewaytest.NewUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		e.requests.Add(1)
		if handler != nil {
			handler(w, r)
			return
		}
		_, _ = io.WriteString(w, "ok")
	}))
	all := append(e.up.Options(),
		gateway.WithAuthenticator(gatewaytest.Authenticator{"agent": identity()}),
		gateway.WithDecider(d),
		gateway.WithCertificates(e.ca),
	)
	g, err := gateway.New(append(all, opts...)...)
	if err != nil {
		t.Fatalf("gateway.New: %v", err)
	}
	e.gateway, e.proxy = g, gatewaytest.NewServer(t, g)
	return e
}

// reaches says whether a client that trusts roots gets an answer.
func (e *env) reaches(t *testing.T, roots *x509.CertPool) bool {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, e.up.URL("/"), nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := e.proxy.Client(t, "agent", roots).Do(req)
	if err != nil {
		return false
	}
	defer func() { _ = resp.Body.Close() }()
	return resp.StatusCode == http.StatusOK
}

// The table of what the gateway's mode and the demands of the layers give,
// driven through a gateway: a client that trusts only the gateway's authority
// gets through an inspected connection, one that trusts only the upstream gets
// through a tunnel.
func TestInspectionTable(t *testing.T) {
	t.Parallel()
	const (
		inspected = "inspect"
		tunneled  = "tunnel"
		refused   = "refuse"
	)
	demands := []struct {
		name  string
		modes []string
	}{
		{"nothing", nil},
		{"inspect", []string{egress.TLSInspect}},
		{"passthrough", []string{egress.TLSPassthrough}},
		{"both", []string{egress.TLSInspect, egress.TLSPassthrough}},
	}
	rows := []struct {
		name      string
		mode      gateway.TLSMode
		exception bool
		want      [4]string // by demand, in the order above
	}{
		{"required without an exception", gateway.TLSRequired, false, [4]string{inspected, inspected, refused, refused}},
		{"required with an exception", gateway.TLSRequired, true, [4]string{inspected, inspected, tunneled, refused}},
		{"selective", gateway.TLSSelective, false, [4]string{inspected, inspected, tunneled, refused}},
		{"passthrough", gateway.TLSPassthrough, false, [4]string{tunneled, refused, tunneled, refused}},
		{"disabled", gateway.TLSDisabled, false, [4]string{refused, refused, tunneled, refused}},
	}
	for _, row := range rows {
		for i, demand := range demands {
			for _, from := range []string{"guards", "a grant"} {
				// A grant demands by being one of the layers that ask.
				t.Run(row.name+"/"+demand.name+" by "+from, func(t *testing.T) {
					t.Parallel()
					layers := []policy.Layer{grant(pol("access", allow("host", `destination.host == "api.example.com"`)))}
					for n, mode := range demand.modes {
						r := allow("demand", "", tlsMode(mode))
						if from == "a grant" && n == 0 {
							layers[0].Policies = append(layers[0].Policies, pol("ask", r))
							continue
						}
						layers = append(layers, guard("level"+string(rune('a'+n)), pol("level"+string(rune('a'+n)), r)))
					}
					d := decider(t, compile(t, layers...), egress.WithTLSMode(row.mode))
					opts := []gateway.Option{gateway.WithTLSMode(row.mode)}
					if row.exception {
						opts = append(opts, gateway.WithTunnelExceptions(func(gateway.Operation) bool { return true }))
					}
					e := newEnv(t, d, nil, opts...)

					got := refused
					inside, through := e.reaches(t, e.ca.Pool()), e.reaches(t, e.up.Pool())
					switch {
					case inside && through:
						t.Fatal("both clients got through")
					case inside:
						got = inspected
					case through:
						got = tunneled
					}
					if got != row.want[i] {
						t.Errorf("got %s, want %s", got, row.want[i])
					}
					if want := row.want[i] != refused; want != (e.requests.Load() == 1) {
						t.Errorf("upstream saw %d requests", e.requests.Load())
					}
				})
			}
		}
	}
}

// level is a random set of settings for one level.
func level(t *testing.T, r *rand.Rand, id string) (policy.Policy, egress.InspectionSettings) {
	t.Helper()
	s := egress.InspectionSettings{Mode: []string{
		egress.InspectionRequired, egress.InspectionSelective, egress.InspectionDisabled,
	}[r.IntN(3)]}
	if s.Mode == egress.InspectionRequired {
		for _, h := range []string{host, "*.example.com", "other.example.com"} {
			if r.IntN(3) == 0 {
				s.Exceptions = append(s.Exceptions, egress.Exception{Host: h, Port: []uint16{443, 8443}[r.IntN(2)]})
			}
		}
	}
	p, err := egress.InspectionPolicy(id, s)
	if err != nil {
		t.Fatal(err)
	}
	return p, s
}

// childLayers are random layers below a parent: settings, grants that ask for
// either handling, and rules that test only the host.
func childLayers(t *testing.T, r *rand.Rand) []policy.Layer {
	t.Helper()
	grants := []policy.Rule{allow("any", "")}
	for i := range r.IntN(3) {
		grants = append(grants, allow("ask"+string(rune('a'+i)),
			[]string{"", `destination.host == "api.example.com"`, `action == "network.connect"`}[r.IntN(3)],
			tlsMode([]string{egress.TLSInspect, egress.TLSPassthrough}[r.IntN(2)])))
	}
	layers := []policy.Layer{grant(pol("access", grants...))}
	for i := range r.IntN(4) {
		name := "child" + string(rune('a'+i))
		p, _ := level(t, r, name)
		layers = append(layers, guard(name, p))
	}
	return layers
}

// Whatever the layers below a level say, a demand of that level holds: when it
// demands inspection there is never a tunnel, and when it demands passthrough
// no request is ever read.
func TestChildNeverBeatsParent(t *testing.T) {
	t.Parallel()
	r := rand.New(rand.NewPCG(1, 2)) //nolint:gosec // a reproducible property test
	seen := map[string]int{}
	for i := range 1500 {
		parent, settings := level(t, r, "parent")
		demandsPassthrough := settings.Mode == egress.InspectionDisabled
		demandsInspect := settings.Mode == egress.InspectionRequired &&
			!slices.ContainsFunc(settings.Exceptions, func(x egress.Exception) bool {
				return x.Port == 443 && (x.Host == host || x.Host == "*.example.com")
			})

		layers := append(childLayers(t, r), guard("parent", parent))
		mode := gateway.TLSMode(r.IntN(4))
		d := decider(t, compile(t, layers...), egress.WithTLSMode(mode))
		op := connectOp(host)
		op.WillInspect = mode == gateway.TLSRequired && r.IntN(2) == 0
		connection, connectErr := d.Decide(t.Context(), op, true)
		request, requestErr := d.Decide(t.Context(), requestOp("GET", "/"), true)

		if demandsInspect {
			seen["inspect"]++
			if connectErr == nil && connection.Passthrough {
				t.Fatalf("case %d: a child made a tunnel the parent forbids: mode %s, %+v", i, mode, layers)
			}
		}
		if demandsPassthrough {
			seen["passthrough"]++
			if requestErr == nil && request.Allow {
				t.Fatalf("case %d: a child let a request be read that the parent forbids: %+v", i, layers)
			}
			if connectErr == nil && connection.Allow && !connection.Passthrough {
				t.Fatalf("case %d: a child made the connection inspected: mode %s, %+v", i, mode, layers)
			}
		}
		if connectErr == nil && connection.Passthrough {
			seen["tunnel"]++
		}
	}
	for _, k := range []string{"inspect", "passthrough", "tunnel"} {
		if seen[k] < 50 {
			t.Errorf("only %d cases with %s: the property was hardly tried", seen[k], k)
		}
	}
}
