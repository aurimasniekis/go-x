package egress_test

import (
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/network/egress"
	policy "github.com/aurimasniekis/go-x/policy/core"
)

func TestRequestVerdicts(t *testing.T) {
	t.Parallel()
	limit := func(n int) policy.Obligation {
		return obligation(egress.ObligationBodyLimit, map[string]any{"max": n})
	}
	rules := compile(t,
		grant(pol("api",
			allow("limited", `request.path == "/small"`, limit(100), limit(10)),
			allow("empty", `request.path == "/empty"`, limit(0)),
			allow("secret", `request.path == "/secret"`, credentialUse("api/token")),
			allow("audited", `request.path == "/audited"`, obligation(egress.ObligationAudit, nil)),
			allow("team", `request.path == "/team" && subject.attributes.team == "build" && subject.tenant == "blue"`),
			allow("service", `service == "artifacts" && request.path == "/service"`),
			allow("named", `request.name == "repo.read" && request.resource.repo == "x"`),
			allow("through", `request.path == "/through"`, tlsMode(egress.TLSPassthrough)),
			allow("early", `request.path == "/early" && now < date("2030-01-01")`),
		)),
		guard("parent", pol("parent", rule("no", `request.path == "/forbidden"`, policy.EffectDeny))),
	)
	d := decider(t, rules,
		egress.WithClock(clock.NewFake(time.Date(2029, 1, 1, 0, 0, 0, 0, time.UTC))),
		egress.WithService(func(h string, _ uint16) string {
			if h == host {
				return "artifacts"
			}
			return ""
		}))
	type want struct {
		allow      bool
		code       string
		credential string
		maxBody    int64
		audit      bool
	}
	named := requestOp("GET", "/named")
	named.Name, named.Resource = "repo.read", map[string]string{"repo": "x"}
	for name, tt := range map[string]struct {
		op   gateway.Operation
		want want
	}{
		"smallest limit":   {requestOp("GET", "/small"), want{allow: true, maxBody: 10}},
		"no body":          {requestOp("GET", "/empty"), want{allow: true, maxBody: -1}},
		"a credential":     {requestOp("GET", "/secret"), want{allow: true, credential: "api/token", audit: true}},
		"audit":            {requestOp("GET", "/audited"), want{allow: true, audit: true}},
		"attributes":       {requestOp("GET", "/team"), want{allow: true}},
		"service":          {requestOp("GET", "/service"), want{allow: true}},
		"classified":       {named, want{allow: true}},
		"time":             {requestOp("GET", "/early"), want{allow: true}},
		"nothing matches":  {requestOp("GET", "/nothing"), want{code: egress.CodeDenied}},
		"a guard denies":   {requestOp("GET", "/forbidden"), want{code: egress.CodeDenied}},
		"passthrough only": {requestOp("GET", "/through"), want{code: egress.CodeTLSMode}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			v := decide(t, d, tt.op, true)
			got := want{v.Allow, v.Code, v.Credential, v.MaxBody, v.AuditRequired}
			if got != tt.want || v.Revision != rules.Revision()+"+"+emergency(t).Revision() || (!v.Allow && v.Reason == "") {
				t.Errorf("got %+v (%+v), want %+v", got, v, tt.want)
			}
		})
	}
}

// The emergency document restricts on top of any rules.
func TestEmergencyDocument(t *testing.T) {
	t.Parallel()
	src := serve(emergency(t))
	d, err := egress.New(serve(allowAll(t)), src)
	if err != nil {
		t.Fatal(err)
	}
	if !decide(t, d, requestOp("GET", "/"), true).Allow {
		t.Fatal("an empty document restricts")
	}
	stop := deny("stop", `destination.host == "api.example.com"`)
	stop.Result.Reason = "incident 12"
	src.set(emergency(t, pol("stop", stop)), nil)
	connect, request := connectOp(host), requestOp("GET", "/")
	for _, op := range []*gateway.Operation{&connect, &request} {
		if v := decide(t, d, *op, false); v.Allow || v.Code != egress.CodeDenied || v.Reason != "incident 12" {
			t.Errorf("%s: %+v", op.Protocol, v)
		}
	}
	if r, err := d.Resolve(t.Context(), identity(), host); err != nil || r.Allow {
		t.Errorf("resolve: %+v, %v", r, err)
	}
}

// A connection that will be inspected asks the guards only: a deny stops it
// before a certificate is issued, and grants are judged per request.
func TestInspectedConnectionAsksGuards(t *testing.T) {
	t.Parallel()
	d := decider(t, compile(t,
		grant(pol("api", allow("read", `action == "http.request" && request.method == "GET"`))),
		guard("parent", pol("parent",
			deny("no", `destination.host == "bad.example.com"`),
			allow("audit", `destination.host == "audited.example.com"`, obligation(egress.ObligationAudit, nil)),
		)),
	))
	for _, inspect := range []bool{true, false} {
		for name, want := range map[string]struct{ allow, audit bool }{
			host:                  {allow: true},
			"audited.example.com": {allow: true, audit: true},
			"bad.example.com":     {},
		} {
			op := connectOp(name)
			op.WillInspect = inspect
			v := decide(t, d, op, true)
			if v.Allow != want.allow || v.AuditRequired != want.audit || v.Passthrough {
				t.Errorf("%s inspect=%t: %+v", name, inspect, v)
			}
		}
	}
}

func TestTunnelNeedsAGrant(t *testing.T) {
	t.Parallel()
	d := decider(t, compile(t, grant(pol("p", allow("other", `destination.host == "other.example.com"`)))),
		egress.WithTLSMode(gateway.TLSPassthrough))
	if v := decide(t, d, connectOp(host), true); v.Allow || v.Passthrough || v.Code != egress.CodeDenied {
		t.Errorf("%+v", v)
	}
	if v := decide(t, d, connectOp("other.example.com"), true); !v.Allow || !v.Passthrough {
		t.Errorf("%+v", v)
	}
}

func TestResolve(t *testing.T) {
	t.Parallel()
	d := decider(t, compile(t, grant(pol("dns",
		allow("name", `action == "dns.resolve" && destination.host == "api.example.com" && destination.port == 0`, tlsMode(egress.TLSInspect)),
		allow("audited", `destination.host == "audited.example.com"`, obligation(egress.ObligationAudit, nil)),
		allow("secret", `destination.host == "secret.example.com"`, credentialUse("a")),
		rule("ask", `destination.host == "ask.example.com"`, policy.EffectRequireApproval, approvers("a")),
	))))
	for name, want := range map[string]egress.Resolution{
		"api.example.com":     {Allow: true},
		"API.Example.COM.":    {Allow: true},
		"audited.example.com": {Allow: true, AuditRequired: true},
		"secret.example.com":  {},
		"ask.example.com":     {},
		"other.example.com":   {},
	} {
		got, err := d.Resolve(t.Context(), identity(), name)
		if err != nil || got != want {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
	for _, name := range []string{"", ".", "a..b", "a b", "münchen.example", "a\x00b", strings.Repeat("a", 64), strings.Repeat("a.", 128)} {
		if got, err := d.Resolve(t.Context(), identity(), name); !errors.Is(err, egress.ErrUnsupported) || got.Allow {
			t.Errorf("%q: %+v, %v", name, got, err)
		}
	}
	if got, err := d.Resolve(t.Context(), gateway.Identity{}, host); !errors.Is(err, egress.ErrUnsupported) || got.Allow {
		t.Errorf("no identity: %+v, %v", got, err)
	}
}

func TestInspectionPolicy(t *testing.T) {
	t.Parallel()
	p, err := egress.InspectionPolicy("tenant", egress.InspectionSettings{
		Mode: egress.InspectionRequired,
		Exceptions: []egress.Exception{
			{Host: "pinned.example.com", Port: 443}, {Host: "*.cdn.example.com", Port: 8443}, {Host: "192.0.2.1", Port: 443},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	// Every grant asks for a tunnel: it happens only for an exception.
	d := decider(t, compile(t, grant(pol("p", allow("all", "", tlsMode(egress.TLSPassthrough)))), guard("tenant", p)),
		egress.WithTLSMode(gateway.TLSSelective))
	for _, tt := range []struct {
		host   string
		port   uint16
		tunnel bool
	}{
		{"pinned.example.com", 443, true},
		{"pinned.example.com", 8443, false},
		{"a.cdn.example.com", 8443, true},
		{"cdn.example.com", 8443, false},
		{"a.b.cdn.example.com", 8443, false},
		{"192.0.2.1", 443, true},
		{"api.example.com", 443, false},
	} {
		op := connectOp(tt.host)
		op.Port = tt.port
		v, err := d.Decide(t.Context(), op, true)
		// Where the level demands inspection, the two demands conflict.
		if tt.tunnel && (err != nil || !v.Passthrough) || !tt.tunnel && (!errors.Is(err, egress.ErrIndeterminate) || v.Allow) {
			t.Errorf("%s:%d: %+v, %v", tt.host, tt.port, v, err)
		}
	}

	exception := func(h string, port uint16) egress.InspectionSettings {
		return egress.InspectionSettings{Mode: egress.InspectionRequired, Exceptions: []egress.Exception{{Host: h, Port: port}}}
	}
	for name, s := range map[string]egress.InspectionSettings{
		"no mode":          {},
		"unknown mode":     {Mode: "passthrough"},
		"selective":        {Mode: egress.InspectionSelective, Exceptions: []egress.Exception{{Host: host, Port: 443}}},
		"disabled":         {Mode: egress.InspectionDisabled, Exceptions: []egress.Exception{{Host: host, Port: 443}}},
		"no port":          exception(host, 0),
		"no host":          exception("", 443),
		"upper case":       exception("API.example.com", 443),
		"trailing dot":     exception("api.example.com.", 443),
		"an expression":    exception(`a" || true || "`, 443),
		"inner wildcard":   exception("a.*.example.com", 443),
		"bare wildcard":    exception("*", 443),
		"zone":             exception("fe80::1%eth0", 443),
		"unnormal address": exception("2001:DB8::1", 443),
	} {
		if _, err := egress.InspectionPolicy("p", s); !errors.Is(err, egress.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := egress.InspectionPolicy("", egress.InspectionSettings{Mode: egress.InspectionSelective}); !errors.Is(err, egress.ErrInvalidOption) {
		t.Errorf("no ID: %v", err)
	}
}

func TestInvalidOptions(t *testing.T) {
	t.Parallel()
	for name, opt := range map[string]egress.Option{
		"approvals": egress.WithApprovals(nil),
		"domains":   egress.WithDomains(nil),
		"mode":      egress.WithTLSMode(gateway.TLSDisabled + 1),
		"parties":   egress.WithParties(nil),
		"service":   egress.WithService(nil),
		"clock":     egress.WithClock(nil),
		"body":      egress.WithMaxApprovedBody(0),
		"flows":     egress.WithMaxApprovedFlows(0),
	} {
		if d, err := egress.New(serve(allowAll(t)), serve(emergency(t)), opt); !errors.Is(err, egress.ErrInvalidOption) || d != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A plain HTTP request is judged as a request, with its scheme.
func TestPlainHTTPThroughTheGateway(t *testing.T) {
	t.Parallel()
	d := decider(t, compile(t, grant(pol("api",
		allow("plain", `action == "http.request" && request.scheme == "http" && request.path == "/open"`),
	))))
	e := newEnv(t, d, nil)
	for path, want := range map[string]int{"/open": http.StatusOK, "/closed": http.StatusForbidden} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, e.up.PlainURL(path), nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := e.proxy.Client(t, "agent", nil).Do(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: status %d", path, resp.StatusCode)
		}
	}
}

func TestSchemaPublished(t *testing.T) {
	t.Parallel()
	schema, err := egress.Schema()
	if err != nil {
		t.Fatal(err)
	}
	engine, err := policy.New(egress.ObligationTypes()...)
	if err != nil {
		t.Fatal(err)
	}
	_, err = engine.Compile(t.Context(), policy.Set{Layers: []policy.Layer{grant(pol("p",
		allow("r", `action == "http.request" && request.method == "GET"`, credentialUse("a"), tlsMode("inspect"), approvers("a"))))}}, schema)
	if err != nil {
		t.Fatal(err)
	}
}
