package credential_test

import (
	"context"
	"net/http"
	"testing"

	credential "github.com/aurimasniekis/go-x/credential/core"
)

const secret = "s3cr3t-Value-4711"

func binding(p credential.Provider) credential.Binding {
	return credential.Binding{
		Tenant: "acme", Ref: "api",
		Hosts:    []string{"api.example.com", "*.files.example.com", "192.0.2.7", "2001:db8::1"},
		Scheme:   credential.Bearer,
		Provider: p,
	}
}

func newBroker(t *testing.T, bindings []credential.Binding, opts ...credential.Option) *credential.Broker {
	t.Helper()
	b, err := credential.New(bindings, opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return b
}

func newRequest(t *testing.T, url string) *http.Request {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	return req
}

// attach runs one Attach of "api" and reports the Authorization header.
func attach(ctx context.Context, t *testing.T, b *credential.Broker) (string, func(int), error) {
	t.Helper()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "https://api.example.com/", nil)
	if err != nil {
		t.Fatalf("NewRequest: %v", err)
	}
	done, err := b.Attach(ctx, "acme", "api", req)
	return req.Header.Get("Authorization"), done, err
}
