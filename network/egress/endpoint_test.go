package egress_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/gateway/core/gatewaytest"
	"github.com/aurimasniekis/go-x/network/egress"
	policy "github.com/aurimasniekis/go-x/policy/core"
)

func endpointOp(name, method, path string) gateway.Operation {
	op := requestOp(method, path)
	op.Entry, op.Endpoint = gateway.EntryEndpoint, name
	return op
}

func endpointRules(tb testing.TB) *egress.Rules {
	tb.Helper()
	return compile(tb,
		grant(pol("api",
			allow("models", `action == "http.request" && endpoint == "models" && request.method == "GET"`),
			allow("admin", `action == "http.request" && endpoint == "admin"`))),
		guard("company", pol("closed", deny("no-admin", `endpoint == "admin"`))),
	)
}

func TestEndpointByName(t *testing.T) {
	t.Parallel()
	d := decider(t, endpointRules(t))
	for name, want := range map[string]bool{"models": true, "admin": false, "unknown": false} {
		if v := decide(t, d, endpointOp(name, "GET", "/v1"), true); v.Allow != want || !want && v.Code != egress.CodeDenied {
			t.Errorf("%s: %+v", name, v)
		}
	}
	// The other ways in have no endpoint.
	if v := decide(t, d, requestOp("GET", "/v1"), true); v.Allow {
		t.Errorf("through the proxy: %+v", v)
	}
	socket := endpointOp("models", "GET", "/v1")
	socket.Protocol = gateway.ProtocolWebSocket
	if v := decide(t, d, socket, true); v.Code != egress.CodeWebSocket {
		t.Errorf("upgrade: %+v", v)
	}
}

func TestEndpointOperationsThatMakeNoSense(t *testing.T) {
	t.Parallel()
	d := decider(t, endpointRules(t))
	nameless := endpointOp("", "GET", "/")
	strayName := requestOp("GET", "/")
	strayName.Endpoint = "models"
	connect := connectOp(host)
	connect.Entry, connect.Endpoint = gateway.EntryEndpoint, "models"
	for name, op := range map[string]gateway.Operation{"nameless": nameless, "stray name": strayName, "connect": connect} {
		if _, err := d.Decide(t.Context(), op, true); !isUnsupported(err) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// What the upstream may have seen changes neither the answer nor what an
// approval is bound to; the endpoint is part of it.
func TestEndpointApproval(t *testing.T) {
	t.Parallel()
	m := manager(t)
	d := decider(t, compile(t, grant(pol("p", rule("write", `destination.host == "api.example.com"`,
		policy.EffectRequireApproval, approvers("maintainers"))))), egress.WithApprovals(m))

	id := pending(t, d, endpointOp("models", "POST", "/items"))
	sent := endpointOp("models", "POST", "/items")
	sent.SentUpstream = true
	if again := pending(t, d, sent); again != id {
		t.Errorf("SentUpstream filed %s besides %s", again, id)
	}
	if other := pending(t, d, endpointOp("other", "POST", "/items")); other == id {
		t.Error("another endpoint shares the approval")
	}
	if proxy := pending(t, d, requestOp("POST", "/items")); proxy == id {
		t.Error("the proxy shares the approval")
	}
	filed, err := m.Get(t.Context(), id)
	if err != nil {
		t.Fatal(err)
	}
	if got := filed.Operation.Parameters["endpoint"]; got != "models" {
		t.Errorf("endpoint of the approval: %v", got)
	}
}

// tokenAuthenticator knows one bearer token.
func (*env) tokenAuthenticator(_ context.Context, r *http.Request) (gateway.Identity, error) {
	if r.Header.Get("Authorization") != "Bearer agent" {
		return gateway.Identity{}, gatewaytest.ErrUnknownUser
	}
	return identity(), nil
}

// An endpoint request is judged by the same rules, by its name, and its
// transforms and limit are carried out by the gateway.
func TestEndpointThroughTheGateway(t *testing.T) {
	t.Parallel()
	d := decider(t, compile(t, grant(pol("api",
		allow("models", `action == "http.request" && endpoint == "models"`,
			headers(egress.ObligationRequestHeaders, map[string]any{"X-Team": "build"}, "X-Client-Trace"),
			headers(egress.ObligationResponseHeaders, map[string]any{"Cache-Control": "no-store"}, "Server"),
			responseLimit(5)),
	))))
	var mu sync.Mutex
	var seen http.Header
	e := newEnv(t, d, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		seen = r.Header.Clone()
		mu.Unlock()
		w.Header().Set("Server", "upstream/1.0")
		_, _ = io.WriteString(w, strings.TrimPrefix(r.URL.Path, "/")) //nolint:gosec // plain text to a test client
	})
	endpoints, err := e.gateway.NewEndpointHandler(gateway.EndpointConfig{
		Endpoints: []gateway.Endpoint{
			{Name: "models", Upstream: e.up.URL(""), Plaintext: true},
			{Name: "other", Upstream: e.up.URL(""), Plaintext: true},
		},
		Authenticator:   gateway.AuthenticatorFunc(e.tokenAuthenticator),
		IdentityHeaders: []string{"Authorization"},
	})
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(endpoints)
	t.Cleanup(server.Close)
	get := func(path string) (*http.Response, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer agent")
		req.Header.Set("X-Client-Trace", "abc")
		resp, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp, string(body)
	}

	resp, body := get("/models/short") //nolint:bodyclose // get closes it
	if resp.StatusCode != http.StatusOK || body != "short" || resp.Header.Get("Cache-Control") != "no-store" || resp.Header.Get("Server") != "" {
		t.Errorf("allowed: %d %q %v", resp.StatusCode, body, resp.Header)
	}
	mu.Lock()
	if seen.Get("X-Team") != "build" || seen.Get("X-Client-Trace") != "" || seen.Get("Authorization") != "" {
		t.Errorf("upstream headers: %v", seen)
	}
	mu.Unlock()
	if resp, body := get("/models/too-long"); resp.StatusCode == http.StatusOK || !strings.Contains(body, "response_too_large") { //nolint:bodyclose // get closes it
		t.Errorf("limit: %d %q", resp.StatusCode, body)
	}
	if resp, _ := get("/other/short"); resp.StatusCode != http.StatusForbidden { //nolint:bodyclose // get closes it
		t.Errorf("another endpoint: %d", resp.StatusCode)
	}
}
