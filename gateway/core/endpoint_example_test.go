package gateway_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/netpolicy"
)

// exampleAPI is an upstream on loopback, and a gateway that may reach it.
func exampleAPI(handler http.HandlerFunc, decide gateway.DeciderFunc) (*httptest.Server, *gateway.Gateway) {
	upstream := httptest.NewServer(handler)
	g, err := gateway.New(
		gateway.WithDecider(decide),
		// Only for this example: the upstream is on loopback.
		gateway.WithIPLiterals(),
		gateway.WithNetPolicy(netpolicy.Policy{AllowPrefixes: []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32")}}),
	)
	if err != nil {
		panic(err)
	}
	return upstream, g
}

func exampleGet(url, token string) {
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, url, nil)
	if err != nil {
		panic(err)
	}
	req.Header.Set("Authorization", "Bearer "+token)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		panic(err)
	}
	defer func() { _ = resp.Body.Close() }()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		panic(err)
	}
	fmt.Println(resp.StatusCode, strings.TrimSpace(string(body)))
}

// An endpoint is for a client that can be given a base URL and a token, but no
// proxy and no certificate authority.
func ExampleGateway_NewEndpointHandler() {
	upstream, g := exampleAPI(
		func(w http.ResponseWriter, r *http.Request) {
			// The client's token never gets here.
			_, _ = fmt.Fprintf(w, "%s token=%q", r.URL.Path, r.Header.Get("Authorization")) //nolint:gosec // plain text to a test client
		},
		func(_ context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
			fmt.Println("decide:", op.Identity.ID, op.Entry, op.Endpoint, op.Method, op.Path)
			return gateway.Verdict{Allow: op.Method == http.MethodGet}, nil
		})
	defer upstream.Close()

	endpoints, err := g.NewEndpointHandler(gateway.EndpointConfig{
		// Plaintext because this example has no certificate: see the guide.
		Endpoints: []gateway.Endpoint{{Name: "api", Upstream: upstream.URL + "/v1", Plaintext: true}},
		Hosts:     []string{"127.0.0.1"},
		Authenticator: gateway.AuthenticatorFunc(
			func(_ context.Context, r *http.Request) (gateway.Identity, error) {
				if r.Header.Get("Authorization") != "Bearer lease-token" {
					return gateway.Identity{}, errors.New("unknown token")
				}
				return gateway.Identity{ID: "build-42"}, nil
			}),
		IdentityHeaders: []string{"Authorization"},
	})
	if err != nil {
		panic(err)
	}
	server := httptest.NewServer(endpoints)
	defer server.Close()
	defer func() { _ = g.Shutdown(context.Background()) }()

	exampleGet(server.URL+"/api/models", "lease-token")
	exampleGet(server.URL+"/api/models", "guess")
	// Output:
	// decide: build-42 endpoint api GET /v1/models
	// 200 /v1/models token=""
	// 401 {"code":"unauthenticated","message":"the gateway does not know this client"}
}

// A Verdict changes headers, never bodies, and bounds the response.
func ExampleHeaderTransform() {
	upstream, g := exampleAPI(
		func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("X-Internal-Host", "db-7")
			if r.URL.Path == "/report/dump" {
				_, _ = io.WriteString(w, strings.Repeat("x", 100))
				return
			}
			_, _ = fmt.Fprintf(w, "project=%s", r.Header.Get("X-Project")) //nolint:gosec // plain text to a test client
		},
		func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
			return gateway.Verdict{
				Allow:           true,
				RequestHeaders:  gateway.HeaderTransform{Set: map[string]string{"X-Project": "blue"}},
				ResponseHeaders: gateway.HeaderTransform{Remove: []string{"X-Internal-Host"}},
				MaxResponse:     64,
			}, nil
		})
	defer upstream.Close()
	endpoints, err := g.NewEndpointHandler(gateway.EndpointConfig{
		Endpoints: []gateway.Endpoint{{Name: "report", Upstream: upstream.URL + "/report", Plaintext: true}},
		// Identity comes from the connection here, so the names the
		// gateway is reached under must be given.
		Hosts: []string{"127.0.0.1"},
		Authenticator: gateway.AuthenticatorFunc(
			func(context.Context, *http.Request) (gateway.Identity, error) {
				return gateway.Identity{ID: "build-42"}, nil
			}),
	})
	if err != nil {
		panic(err)
	}
	server := httptest.NewServer(endpoints)
	defer server.Close()
	defer func() { _ = g.Shutdown(context.Background()) }()

	exampleGet(server.URL+"/report/summary", "")
	exampleGet(server.URL+"/report/dump", "")
	// Output:
	// 200 project=blue
	// 502 {"code":"response_too_large","message":"the response is larger than allowed"}
}
