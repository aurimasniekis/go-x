package egress_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/network/egress"
	policy "github.com/aurimasniekis/go-x/policy/core"
)

func headers(kind string, set map[string]any, remove ...string) policy.Obligation {
	p := map[string]any{}
	if len(set) > 0 {
		p["set"] = set
	}
	if len(remove) > 0 {
		names := make([]any, len(remove))
		for i, n := range remove {
			names[i] = n
		}
		p["remove"] = names
	}
	return obligation(kind, p)
}

func responseLimit(n int) policy.Obligation {
	return obligation(egress.ObligationResponseLimit, map[string]any{"max": n})
}

func isUnsupported(err error) bool { return errors.Is(err, egress.ErrUnsupported) }

const (
	toAPI  = `action == "http.request" && destination.host == "api.example.com"`
	onHost = `destination.host == "api.example.com"` // whatever the action
)

func TestObligationsCombineInEitherOrder(t *testing.T) {
	t.Parallel()
	project := pol("project", allow("a", toAPI,
		headers(egress.ObligationRequestHeaders, map[string]any{"x-team": "build", "X_Shared": "1"}, "x-debug"),
		headers(egress.ObligationResponseHeaders, map[string]any{"Cache-Control": "no-store"}),
		responseLimit(1000)))
	company := pol("company", allow("b", toAPI,
		headers(egress.ObligationRequestHeaders, map[string]any{"x-shared": "1"}, "X-Debug", "X-Trace"),
		headers(egress.ObligationResponseHeaders, nil, "Server"),
		responseLimit(10)))
	want := gateway.Verdict{
		Allow: true,
		RequestHeaders: gateway.HeaderTransform{
			Set: map[string]string{"X-Team": "build", "X-Shared": "1"}, Remove: []string{"X-Debug", "X-Trace"},
		},
		ResponseHeaders: gateway.HeaderTransform{Set: map[string]string{"Cache-Control": "no-store"}, Remove: []string{"Server"}},
		MaxResponse:     10,
	}
	for name, layers := range map[string][]policy.Layer{
		"project first": {grant(project), guard("company", company)},
		"company first": {guard("company", company), grant(project)},
		"one layer":     {grant(company, project)},
		"one layer too": {grant(project, company)},
	} {
		v := decide(t, decider(t, compile(t, layers...)), requestOp("GET", "/"), true)
		v.Revision, v.Revalidate = "", 0
		if !reflect.DeepEqual(v, want) {
			t.Errorf("%s: %+v", name, v)
		}
	}
	// The emergency document restricts further.
	d, err := egress.New(serve(compile(t, grant(project))), serve(emergency(t, pol("stop", allow("s", toAPI, responseLimit(0))))))
	if err != nil {
		t.Fatal(err)
	}
	if v := decide(t, d, requestOp("GET", "/"), true); v.MaxResponse != -1 {
		t.Errorf("a limit of 0: %+v", v)
	}
}

func TestContradictoryHeadersGiveNoDecision(t *testing.T) {
	t.Parallel()
	set := func(value string) policy.Obligation {
		return headers(egress.ObligationRequestHeaders, map[string]any{"X-A": value})
	}
	remove := headers(egress.ObligationRequestHeaders, nil, "x_a")
	for name, pair := range map[string][2]policy.Obligation{
		"two values":     {set("1"), set("2")},
		"set and remove": {set("1"), remove},
		"remove and set": {remove, set("1")},
	} {
		d := decider(t, compile(t, grant(pol("p", allow("a", toAPI, pair[0]))), guard("g", pol("q", allow("b", toAPI, pair[1])))))
		if _, err := d.Decide(t.Context(), requestOp("GET", "/"), true); !errors.Is(err, egress.ErrIndeterminate) {
			t.Errorf("%s: %v", name, err)
		}
		// Within one rule it does not compile.
		_, err := egress.Compile(t.Context(), policy.Set{Layers: []policy.Layer{grant(pol("p", allow("a", toAPI, pair[0], pair[1])))}})
		if !errors.Is(err, egress.ErrInvalidRules) {
			t.Errorf("%s in one rule: %v", name, err)
		}
	}
}

func TestHeadersThatDoNotCompile(t *testing.T) {
	t.Parallel()
	set := func(name, value string) policy.Obligation {
		return headers(egress.ObligationRequestHeaders, map[string]any{name: value})
	}
	cases := map[string]policy.Obligation{
		"credential":          set("Authorization", "x"),
		"cookie":              headers(egress.ObligationResponseHeaders, map[string]any{"Set-Cookie": "a=b"}),
		"token by name":       set("X-Vault-Token", "x"),
		"secret by name":      set("X_Client_Secret", "x"),
		"api key by name":     set("X-Acme-API-Key", "x"),
		"password by name":    headers(egress.ObligationResponseHeaders, map[string]any{"X-Password": "x"}),
		"fixed, removed":      headers(egress.ObligationRequestHeaders, nil, "Host"),
		"access key by name":  set("X-Access_Key", "x"),
		"subscription key":    set("Ocp-Apim-Subscription-Key", "x"),
		"jwt by name":         set("X-JWT", "x"),
		"bearer by name":      set("X-Bearer", "x"),
		"passphrase by name":  set("X-Passphrase", "x"),
		"forwarded":           set("X-Forwarded-For", "x"),
		"control character":   set("X-A", "a\r\nX-B: 1"),
		"not a name":          set("X A", "1"),
		"empty":               obligation(egress.ObligationRequestHeaders, map[string]any{}),
		"unknown parameter":   obligation(egress.ObligationRequestHeaders, map[string]any{"add": map[string]any{"X-A": "1"}}),
		"value not a string":  obligation(egress.ObligationRequestHeaders, map[string]any{"set": map[string]any{"X-A": 1}}),
		"negative limit":      responseLimit(-1),
		"response limit text": obligation(egress.ObligationResponseLimit, map[string]any{"max": "1"}),
	}
	for name, o := range cases {
		_, err := egress.Compile(t.Context(), policy.Set{Layers: []policy.Layer{grant(pol("p", allow("a", toAPI, o)))}})
		if !errors.Is(err, egress.ErrInvalidRules) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Removing a header that holds a secret is no secret.
	compile(t, grant(pol("p", allow("a", toAPI, headers(egress.ObligationRequestHeaders, nil, "X-Vault-Token")))))
}

// Every name that rules may set is one the gateway carries out.
func TestGatewayRefusesWhatRulesRefuse(t *testing.T) {
	t.Parallel()
	names := []string{
		"Connection", "Keep-Alive", "Proxy-Connection", "Te", "Trailer", "Transfer-Encoding", "Upgrade", "HTTP2-Settings",
		"Content-Length", "Content-Encoding", "Content-Range", "Expect", "Sec-WebSocket-Key", "Authorization", "Cookie",
		"Cookie2", "Set-Cookie", "Set-Cookie2", "Authentication-Info", "X-Api-Key", "Api-Key", "X-Auth-Token",
		"Private-Token", "X-Goog-Api-Key", "Proxy-Authorization", "Forwarded", "X-Forwarded-Host", "X-Real-Ip", "X-Host", "Via",
		"Host", "X-HTTP-Method-Override", "X-HTTP-Method", "X-Method-Override", "X-HTTP-Path-Override", "X-Original-URL",
		"X-Original-URI", "X-Original-Method", "X-Original-Host", "X-Rewrite-URL", "Alt-Svc",
	}
	var name string
	e := newEnv(t, gateway.DeciderFunc(func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
		return gateway.Verdict{Allow: true, RequestHeaders: gateway.HeaderTransform{Remove: []string{name}}}, nil
	}), nil)
	client := e.proxy.Client(t, "agent", nil)
	for _, name = range names {
		_, err := egress.Compile(t.Context(), policy.Set{Layers: []policy.Layer{grant(pol("p",
			allow("a", toAPI, headers(egress.ObligationRequestHeaders, nil, name))))}})
		if !errors.Is(err, egress.ErrInvalidRules) {
			t.Errorf("%s compiles: %v", name, err)
		}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, e.up.PlainURL("/"), nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if !strings.Contains(string(body), "transform_refused") {
			t.Errorf("the gateway carries out %s: %d %s", name, resp.StatusCode, body)
		}
	}
}

func TestWhatCannotBeCarriedOutDoesNotCompile(t *testing.T) {
	t.Parallel()
	set := headers(egress.ObligationRequestHeaders, map[string]any{"X-A": "1"})
	connect := `action == "network.connect" && destination.host == "api.example.com"`
	for name, r := range map[string]policy.Rule{
		"headers beside a tunnel": allow("a", onHost, set, tlsMode(egress.TLSPassthrough)),
		"limit beside a tunnel":   allow("a", onHost, responseLimit(1), tlsMode(egress.TLSPassthrough)),
		"headers on a connection": allow("a", connect, set),
		"limit on a connection":   allow("a", connect, responseLimit(1)),
		"limit beside websocket":  allow("a", toAPI, responseLimit(1), webSocketAllow()),
		"limit on websocket":      allow("a", toAPI+" && request.websocket", responseLimit(1)),
	} {
		_, err := egress.Compile(t.Context(), policy.Set{Layers: []policy.Layer{grant(pol("p", r))}})
		if !errors.Is(err, egress.ErrInvalidRules) {
			t.Errorf("%s: %v", name, err)
		}
	}
	// Headers go with a WebSocket, and a limit with everything but one.
	compile(t, grant(pol("p",
		allow("a", toAPI, set, webSocketAllow()),
		allow("b", toAPI+" && !request.websocket", responseLimit(1)))))
	both := compile(t, grant(pol("p", allow("a", `action in ["network.connect", "http.request"]`, set))))
	if w := both.Warnings(); len(w) != 1 || !strings.Contains(w[0], egress.ObligationRequestHeaders) {
		t.Errorf("warnings: %v", w)
	}
}

func TestTunnelsAndWebSocketsAreRefused(t *testing.T) {
	t.Parallel()
	set := headers(egress.ObligationRequestHeaders, map[string]any{"X-A": "1"})
	passthrough := allow("tunnel", `action == "network.connect"`, tlsMode(egress.TLSPassthrough))
	for name, o := range map[string]policy.Obligation{
		"request headers":  set,
		"response headers": headers(egress.ObligationResponseHeaders, nil, "Server"),
		"response limit":   responseLimit(1),
	} {
		// A rule without a test of the action applies to the tunnel too.
		d := decider(t, compile(t, grant(pol("p", passthrough, allow("more", onHost, o)))), egress.WithTLSMode(gateway.TLSSelective))
		if v := decide(t, d, connectOp(host), true); v.Allow || v.Code != egress.CodeTunnel {
			t.Errorf("%s in a tunnel: %+v", name, v)
		}
		// And one about requests only is seen inside.
		d = decider(t, compile(t, grant(pol("p", passthrough, allow("more", toAPI, o)))),
			egress.WithTLSMode(gateway.TLSSelective))
		if v := decide(t, d, connectOp(host), true); v.Allow || v.Code != egress.CodeTunnel {
			t.Errorf("%s on requests of a tunneled host: %+v", name, v)
		}
		// The connection that is inspected is not refused.
		inspected := connectOp(host)
		inspected.WillInspect = true
		d = decider(t, compile(t, grant(pol("p", allow("more", onHost, o)))))
		if v := decide(t, d, inspected, true); !v.Allow || !reflect.DeepEqual(v.RequestHeaders, gateway.HeaderTransform{}) || v.MaxResponse != 0 {
			t.Errorf("%s on an inspected connection: %+v", name, v)
		}
		// A rule that applies to everything but requests is not seen inside.
		d = decider(t, compile(t, grant(pol("p", passthrough), pol("q", allow("more", onHost+` && action != "http.request"`, o)))),
			egress.WithTLSMode(gateway.TLSSelective))
		if v := decide(t, d, connectOp(host), true); v.Allow || v.Code != egress.CodeTunnel {
			t.Errorf("%s on the connection of a tunnel: %+v", name, v)
		}
		d = decider(t, compile(t, grant(pol("p", allow("more", onHost, o)))))
		if res, err := d.Resolve(t.Context(), identity(), host); err != nil || res.Allow {
			t.Errorf("%s on a lookup: %+v %v", name, res, err)
		}
	}

	// A limit from another rule refuses the upgrade.
	d := decider(t, compile(t, grant(pol("p", allow("a", toAPI, webSocketAllow()))), guard("g", pol("q", allow("b", toAPI, responseLimit(1))))))
	if v := decide(t, d, upgradeOp(), true); v.Allow || v.Code != egress.CodeWebSocket || v.MaxResponse != 0 {
		t.Errorf("upgrade: %+v", v)
	}
}

// The order that refuses a tunnel is named to the operator, not to the client.
func TestTunnelRefusalNamesTheRule(t *testing.T) {
	t.Parallel()
	d := decider(t, compile(t,
		grant(pol("p", allow("tunnel", `action == "network.connect"`, tlsMode(egress.TLSPassthrough)))),
		guard("company", pol("methods", deny("no-delete", `action == "http.request" && request.method == "DELETE" && destination.host == "other.example.com"`))),
	), egress.WithTLSMode(gateway.TLSSelective))
	const told = "a rule for this host has to see the request"
	explain := func(d *egress.Decider) string {
		t.Helper()
		if v := decide(t, d, connectOp(host), true); v.Code != egress.CodeTunnel || v.Reason != told {
			t.Errorf("the client is told %+v", v)
		}
		e, err := d.Explain(t.Context(), connectOp(host))
		if err != nil || e.Verdict.Reason != told {
			t.Fatalf("Explain: %+v, %v", e.Verdict, err)
		}
		// The evaluations without the request are part of the answer.
		if !slices.ContainsFunc(e.Evaluations, func(v egress.Evaluation) bool { return v.Action == egress.ActionRequest }) {
			t.Errorf("no evaluation without the request in %+v", e.Evaluations)
		}
		return e.Tunnel
	}
	why := explain(d)
	for _, want := range []string{`rule "no-delete"`, `policy "methods"`, `layer "company"`, "host test first", "left to right"} {
		if !strings.Contains(why, want) {
			t.Errorf("%q lacks %s", why, want)
		}
	}
	// A rule that applies to the host is named without blaming the order.
	d = decider(t, compile(t, grant(pol("p",
		allow("tunnel", `action == "network.connect"`, tlsMode(egress.TLSPassthrough)),
		allow("key", toAPI, credentialUse("a"))))), egress.WithTLSMode(gateway.TLSSelective))
	why = explain(d)
	if !strings.Contains(why, `rule "key" of policy "p" in layer "grants" applies`) || strings.Contains(why, "left to right") {
		t.Errorf("why %q", why)
	}
}

// A CONNECT to a host no rule names is allowed when it will be inspected, and
// the requests inside it are refused.
func TestConnectToAnUnnamedHost(t *testing.T) {
	t.Parallel()
	d := decider(t, compile(t, grant(pol("p", allow("a", toAPI)))))
	connect := connectOp("unnamed.example.org")
	connect.WillInspect = true
	if v := decide(t, d, connect, true); !v.Allow || v.Passthrough {
		t.Errorf("CONNECT: %+v", v)
	}
	request := requestOp("GET", "/")
	request.Host = connect.Host
	if v := decide(t, d, request, true); v.Allow {
		t.Errorf("request: %+v", v)
	}
}

// Open flows keep running while their transforms and limit stay, and are cut
// when a changed policy changes them.
func TestRedecisionOfTransforms(t *testing.T) {
	t.Parallel()
	rules := func(value string, limit int) *egress.Rules {
		return compile(t, grant(pol("p", allow("a", toHost,
			headers(egress.ObligationRequestHeaders, map[string]any{"X-A": value, "X-B": "b", "X-C": "c"}, "X-D", "X-E"),
			headers(egress.ObligationResponseHeaders, map[string]any{"X-F": "f"}, "Server"),
			responseLimit(limit)))))
	}
	for name, changed := range map[string]*egress.Rules{"header": rules("2", 1000), "limit": rules("1", 999)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			src := serve(rules("1", 1000))
			d, err := egress.New(src, serve(emergency(t)))
			if err != nil {
				t.Fatal(err)
			}
			next := make(chan struct{})
			t.Cleanup(func() { close(next) })
			e := newEnv(t, d, func(w http.ResponseWriter, r *http.Request) {
				for {
					_, _ = io.WriteString(w, "line\n")
					_ = http.NewResponseController(w).Flush()
					select {
					case <-next:
					case <-r.Context().Done():
						return
					}
				}
			})
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, e.up.URL("/stream"), nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := e.proxy.Client(t, "agent", e.ca.Pool()).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			line := make([]byte, len("line\n"))
			read := func() {
				t.Helper()
				if _, err := io.ReadFull(resp.Body, line); err != nil {
					t.Fatalf("the stream ended: %v", err)
				}
			}
			read()
			// The same rules, compiled again, cut nothing.
			for range 3 {
				src.set(rules("1", 1000), nil)
				e.gateway.Invalidate()
				next <- struct{}{}
				read()
			}
			src.set(changed, nil)
			e.gateway.Invalidate()
			_, err = io.Copy(io.Discard, resp.Body)
			if timeout, ok := errors.AsType[net.Error](err); err == nil || ok && timeout.Timeout() {
				t.Fatalf("the stream was not cut: %v", err)
			}
		})
	}
	// The order of the obligations' maps does not show.
	d := decider(t, rules("1", 1000))
	first := decide(t, d, requestOp("GET", "/"), true)
	for range 20 {
		v := decide(t, d, requestOp("GET", "/"), false)
		if !slices.Equal(v.RequestHeaders.Remove, first.RequestHeaders.Remove) || !reflect.DeepEqual(v, first) {
			t.Fatalf("%+v, first %+v", v, first)
		}
	}
}

// Under the material change strategy a changed response transform or limit ends
// what an approval covers, although the request is the same.
func TestApprovalAndResponseObligations(t *testing.T) {
	t.Parallel()
	rules := func(extra ...policy.Obligation) *egress.Rules {
		return compile(t, grant(pol("p", rule("w", toHost, policy.EffectRequireApproval,
			append(extra, approvers("maintainers", "invalidation", "invalidate_on_material_change"))...))))
	}
	for name, changed := range map[string]policy.Obligation{
		"header": headers(egress.ObligationResponseHeaders, nil, "Server"),
		"limit":  responseLimit(10),
	} {
		m := manager(t)
		src := serve(rules())
		d, err := egress.New(src, serve(emergency(t)), egress.WithApprovals(m))
		if err != nil {
			t.Fatal(err)
		}
		op := requestOp("POST", "/items")
		approve(t, m, pending(t, d, op), "maria")
		decide(t, d, op, true)
		op.BodyDigest = nil
		if v := decide(t, d, op, false); !v.Allow {
			t.Fatalf("%s, unchanged: %+v", name, v)
		}
		src.set(rules(changed), nil)
		if v := decide(t, d, op, false); v.Allow {
			t.Errorf("%s: %+v", name, v)
		}
	}
}

// A request header transform is part of what an approval is for; see
// TestApprovalBindsTheResponse for the response.
func TestApprovalCoversTransforms(t *testing.T) {
	t.Parallel()
	rules := func(value string) *egress.Rules {
		return compile(t, grant(pol("p", rule("w", toHost, policy.EffectRequireApproval, approvers("maintainers", "uses", 2),
			headers(egress.ObligationRequestHeaders, map[string]any{"X-Env": value})))))
	}
	m := manager(t)
	src := serve(rules("staging"))
	d, err := egress.New(src, serve(emergency(t)), egress.WithApprovals(m))
	if err != nil {
		t.Fatal(err)
	}
	op := requestOp("POST", "/items")
	approve(t, m, pending(t, d, op), "maria")
	if v := decide(t, d, op, true); !v.Allow || v.RequestHeaders.Set["X-Env"] != "staging" {
		t.Fatalf("approved: %+v", v)
	}
	again := op
	again.BodyDigest = nil
	if v := decide(t, d, again, false); !v.Allow {
		t.Fatalf("unchanged: %+v", v)
	}
	src.set(rules("production"), nil)
	if v := decide(t, d, again, false); v.Allow {
		t.Errorf("changed header: %+v", v)
	}
	other := requestOp("POST", "/items")
	other.FlowID = "flw_2"
	if v := decide(t, d, other, true); v.Allow {
		t.Errorf("a use left over from another header: %+v", v)
	}
}
