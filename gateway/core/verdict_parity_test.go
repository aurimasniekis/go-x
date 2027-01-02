package gateway_test

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
)

// One rule set judges all ways in: the same operation gets the same verdict
// through the proxy, a transparent listener and an endpoint.
func TestTheSameVerdictOnEveryWayIn(t *testing.T) {
	t.Parallel()
	e := transparentEnv(t, gateway.WithCredentials(attaching(func(_ context.Context, _, ref string, out *http.Request) (func(int), error) {
		out.Header.Set("Authorization", "Bearer "+ref)
		return func(int) {}, nil
	})))
	upstreamPort := portOf(t, e.server.TLSAddr())
	host := gatewayHost(e)
	e.decider.Set(func(_ context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
		// The CONNECT of the ways that have one.
		if op.Protocol == gateway.ProtocolConnect {
			return gateway.Verdict{Allow: true}, nil
		}
		if op.Host != host || op.Port != upstreamPort || op.Scheme != "https" {
			return gateway.Verdict{Code: "elsewhere"}, nil
		}
		switch op.Method + " " + op.Path {
		case "GET /allow":
			return gateway.Verdict{Allow: true}, nil
		case "GET /credential":
			return gateway.Verdict{Allow: true, Credential: "ref"}, nil
		case "GET /transform":
			return gateway.Verdict{
				Allow:           true,
				RequestHeaders:  gateway.HeaderTransform{Set: map[string]string{"X-Rule": "in"}},
				ResponseHeaders: gateway.HeaderTransform{Set: map[string]string{"X-Rule": "out"}},
			}, nil
		case "GET /limit":
			return gateway.Verdict{Allow: true, MaxResponse: 1}, nil
		case "POST /small":
			return gateway.Verdict{Allow: true, MaxBody: 1}, nil
		}
		return gateway.Verdict{Code: "no_rule"}, nil
	})
	listener := serve(t, e.gateway, upstreamPort, on(upstreamPort, gateway.ServiceTLS))
	endpoint := api(t, e)

	ways := []struct {
		name   string
		client *http.Client
		url    string
		header string
	}{
		{"proxy", e.client("alice"), e.server.URL(""), ""},
		{"transparent", listener.client(t, e.caConfig(host)), e.server.URL(""), ""},
		{"endpoint", endpoint.client(t), endpoint.server.URL + "/api", "Bearer alice"},
	}
	cases := []struct {
		method, path, body string
		status             int
		contains           string
		upstream           int
		auth, rule         string
	}{
		{"GET", "/allow", "", 200, "ok", 1, "", ""},
		{"GET", "/credential", "", 200, "ok", 1, "Bearer ref", ""},
		{"GET", "/transform", "", 200, "ok", 1, "", "in"},
		{"GET", "/limit", "", 502, "response_too_large", 1, "", ""},
		{"POST", "/small", "long", 413, "body_too_large", 0, "", ""},
		{"GET", "/deny", "", 403, "no_rule", 0, "", ""},
		{"DELETE", "/allow", "", 403, "no_rule", 0, "", ""},
		{"GET", "/a/%2e%2e/allow", "", 400, "invalid_path", 0, "", ""},
	}
	for _, c := range cases {
		for _, way := range ways {
			name := way.name + " " + c.method + " " + c.path + " " + strconv.Itoa(c.status)
			req, err := http.NewRequestWithContext(t.Context(), c.method, way.url+c.path, strings.NewReader(c.body))
			if err != nil {
				t.Fatal(err)
			}
			if way.header != "" {
				req.Header.Set("Authorization", way.header)
			}
			before := e.up.count()
			resp, err := way.client.Do(req)
			if err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			body, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err != nil || resp.StatusCode != c.status || !strings.Contains(string(body), c.contains) {
				t.Errorf("%s: %d %q, %v", name, resp.StatusCode, body, err)
			}
			if n := e.up.count() - before; n != c.upstream {
				t.Errorf("%s: %d reached the upstream", name, n)
				continue
			}
			if c.upstream == 0 {
				continue
			}
			got, _ := e.up.last(t)
			if got.Header.Get("Authorization") != c.auth || got.Header.Get("X-Rule") != c.rule {
				t.Errorf("%s: upstream got %v", name, got.Header)
			}
			if want := c.rule != ""; (resp.Header.Get("X-Rule") == "out") != want {
				t.Errorf("%s: response header %q", name, resp.Header.Get("X-Rule"))
			}
		}
	}
}
