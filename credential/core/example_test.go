package credential_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"

	credential "github.com/aurimasniekis/go-x/credential/core"
	"github.com/aurimasniekis/go-x/redact"
)

// A proxy attaches a credential to a request it is about to send. Only a
// bound host can get it.
func Example() {
	broker, err := credential.New([]credential.Binding{{
		Ref:      "github/readonly",
		Hosts:    []string{"api.github.com"},
		Scheme:   credential.Bearer,
		Provider: credential.Static("example-token"),
	}})
	if err != nil {
		panic(err)
	}
	ctx := context.Background()
	for _, url := range []string{"https://api.github.com/user", "https://attacker.example/"} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
		if err != nil {
			panic(err)
		}
		done, err := broker.Attach(ctx, "", "github/readonly", req)
		if err != nil {
			fmt.Println(err)
			continue
		}
		// Send req here, without following redirects, then report the status.
		done(http.StatusOK)
		fmt.Println(req.URL.Host, "got the credential")
	}
	// Output:
	// api.github.com got the credential
	// credential: host is not bound to the credential: "attacker.example" for "github/readonly"
}

// A client that authenticates with a credential it never handles.
func ExampleBroker_Transport() {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, _, _ := r.BasicAuth()
		if user == "ci" {
			_, _ = io.WriteString(w, "hello, ci")
		}
	}))
	defer srv.Close()

	broker, err := credential.New([]credential.Binding{{
		Ref:      "registry",
		Hosts:    []string{"127.0.0.1"},
		Scheme:   credential.Basic,
		Provider: credential.Static("example-password", credential.WithUsername("ci")),
	}})
	if err != nil {
		panic(err)
	}
	client := &http.Client{
		// srv.Client().Transport trusts the test server; nil is
		// http.DefaultTransport.
		Transport: broker.Transport("", "registry", srv.Client().Transport),
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, srv.URL, nil)
	if err != nil {
		panic(err)
	}
	res, err := client.Do(req)
	if err != nil {
		panic(err)
	}
	defer func() { _ = res.Body.Close() }()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		panic(err)
	}
	fmt.Println(string(body))
	// Output: hello, ci
}

// Func connects any source of secrets, here one that can refresh.
func ExampleFunc() {
	token, version := "first", "1"
	provider := credential.Func(func(_ context.Context, stale string) (credential.Material, error) {
		if stale == version {
			token, version = "second", "2"
		}
		return credential.Material{Secret: redact.NewSecret(token), Version: version}, nil
	})
	first, err := provider.Material(context.Background(), "")
	if err != nil {
		panic(err)
	}
	next, err := provider.Material(context.Background(), first.Version)
	if err != nil {
		panic(err)
	}
	fmt.Println(first.Version, next.Version)
	fmt.Println(next) // Material prints as redacted.
	// Output:
	// 1 2
	// [REDACTED]
}

// A pool puts several credentials behind one reference. One the upstream limits
// rests, and later requests take another.
func ExamplePool() {
	pool, err := credential.NewPool([]credential.Member{
		{Name: "first", Provider: credential.Static("example-token-1")},
		{Name: "second", Provider: credential.Static("example-token-2")},
	}, credential.WithStrategy(credential.Ordered))
	if err != nil {
		panic(err)
	}
	broker, err := credential.New([]credential.Binding{{
		Ref: "api", Hosts: []string{"api.example.com"}, Scheme: credential.Bearer, Pool: pool,
	}})
	if err != nil {
		panic(err)
	}
	ctx := context.Background()
	for _, status := range []int{http.StatusTooManyRequests, http.StatusUnauthorized, http.StatusOK} {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.example.com/", nil)
		if err != nil {
			panic(err)
		}
		done, err := broker.Attach(ctx, "", "api", req)
		if err != nil {
			fmt.Println(errors.Is(err, credential.ErrPoolExhausted))
			continue
		}
		done(status) // what the upstream answered
	}
	for _, member := range pool.Stats() {
		fmt.Println(member.Name, member.Chosen, member.Cooled)
	}
	// Output:
	// true
	// first 1 1
	// second 1 1
}

// Replace swaps the whole set of bindings at once.
func ExampleBroker_Replace() {
	binding := credential.Binding{
		Tenant: "acme", Ref: "api", Hosts: []string{"*.api.example.com"},
		Scheme: credential.Header("X-Api-Key"), Provider: credential.Env("EXAMPLE_API_KEY"),
	}
	broker, err := credential.New([]credential.Binding{binding})
	if err != nil {
		panic(err)
	}
	if err := broker.Replace(context.Background(), nil); err != nil {
		panic(err)
	}
	ctx := context.Background()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://eu.api.example.com/", nil)
	if err != nil {
		panic(err)
	}
	_, err = broker.Attach(ctx, "acme", "api", req)
	fmt.Println(errors.Is(err, credential.ErrUnknownRef))

	// A wildcard over a whole top-level domain is refused.
	binding.Hosts = []string{"*.com"}
	fmt.Println(errors.Is(broker.Replace(context.Background(), []credential.Binding{binding}), credential.ErrInvalidBinding))
	// Output:
	// true
	// true
}
