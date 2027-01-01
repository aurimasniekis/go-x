package gatewaytest_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"testing"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/gateway/core/gatewaytest"
)

func ExampleDecider() {
	d := gatewaytest.Allow(gateway.Verdict{Reason: "test"})
	v, err := d.Decide(context.Background(), gateway.Operation{Host: gatewaytest.Host}, true)
	fmt.Println(v.Allow, v.Reason, err, len(d.Calls()))
	// Output: true test <nil> 1
}

func TestFakesTogether(t *testing.T) {
	t.Parallel()
	upstream := gatewaytest.NewUpstream(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, r.URL.Path) //nolint:gosec // plain text to a test client
	}))
	ca := gatewaytest.NewCA(t)
	decider := &gatewaytest.Decider{}
	g, err := gateway.New(append(upstream.Options(),
		gateway.WithAuthenticator(gatewaytest.Authenticator{"alice": {ID: "alice"}}),
		gateway.WithDecider(decider),
		gateway.WithCertificates(ca),
		gateway.WithTLSMode(gateway.TLSSelective),
	)...)
	if err != nil {
		t.Fatal(err)
	}
	proxy := gatewaytest.NewServer(t, g)

	fetch := func(t *testing.T, c *http.Client, url string) (int, string) {
		t.Helper()
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := c.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = resp.Body.Close() }()
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			t.Fatal(err)
		}
		return resp.StatusCode, string(body)
	}

	// The zero Decider refuses.
	if status, _ := fetch(t, proxy.Client(t, "alice", ca.Pool()), upstream.PlainURL("/a")); status != http.StatusForbidden {
		t.Errorf("status %d", status)
	}
	decider.Set(func(_ context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
		return gateway.Verdict{Allow: true, Passthrough: op.Host == gatewaytest.OtherHost}, nil
	})
	for _, url := range []string{upstream.PlainURL("/a"), upstream.URL("/a")} {
		if status, body := fetch(t, proxy.Client(t, "alice", ca.Pool()), url); status != http.StatusOK || body != "/a" {
			t.Errorf("%s: %d %q", url, status, body)
		}
	}
	if status, _ := fetch(t, proxy.Client(t, "", ca.Pool()), upstream.PlainURL("/a")); status != http.StatusProxyAuthRequired {
		t.Errorf("status %d", status)
	}
	if len(decider.Calls()) == 0 {
		t.Error("no calls recorded")
	}
}

func TestResolverAndAuthenticator(t *testing.T) {
	t.Parallel()
	if _, err := (gatewaytest.Resolver{}).LookupNetIP(t.Context(), "ip", "nowhere.test."); err == nil {
		t.Error("an unknown name resolved")
	}
	r, err := http.NewRequestWithContext(t.Context(), http.MethodGet, "http://a.test", nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = gatewaytest.Authenticator{"alice": {ID: "alice"}}.Authenticate(t.Context(), r)
	if !errors.Is(err, gatewaytest.ErrUnknownUser) {
		t.Errorf("error %v", err)
	}
}

func TestCA(t *testing.T) {
	t.Parallel()
	ca := gatewaytest.NewCA(t)
	first, err := ca.Certificate(t.Context(), "t", "192.0.2.1")
	if err != nil {
		t.Fatal(err)
	}
	if again, err := ca.Certificate(t.Context(), "t", "192.0.2.1"); err != nil || again != first {
		t.Errorf("not kept: %v", err)
	}
	if other, err := ca.Certificate(t.Context(), "u", "192.0.2.1"); err != nil || other == first {
		t.Errorf("shared between tenants: %v", err)
	}
}

func TestRunAcceptsAClassifierThatKnowsNothing(t *testing.T) {
	t.Parallel()
	gatewaytest.Run(t, func(t *testing.T) gateway.Classifier {
		t.Helper()
		c, err := gateway.NewRouteClassifier(nil)
		if err != nil {
			t.Fatal(err)
		}
		return c
	})
}
