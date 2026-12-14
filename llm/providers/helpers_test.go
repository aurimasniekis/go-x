package providers_test

import (
	"context"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/llm/core"
)

// recorder is an http.RoundTripper that records requests and answers every
// one with HTTP 401, so a Generate call fails fast and offline.
type recorder struct {
	mu     sync.Mutex
	reqs   []*http.Request
	bodies []string
}

func (r *recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		body, _ = io.ReadAll(req.Body)
	}
	r.mu.Lock()
	r.reqs = append(r.reqs, req)
	r.bodies = append(r.bodies, string(body))
	r.mu.Unlock()
	return &http.Response{
		StatusCode: http.StatusUnauthorized,
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"no"}}`)),
		Request:    req,
	}, nil
}

// lastBody returns the body of the most recent request.
func (r *recorder) lastBody() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.bodies) == 0 {
		return ""
	}
	return r.bodies[len(r.bodies)-1]
}

func (r *recorder) client() *http.Client { return &http.Client{Transport: r} }

// call runs one Generate call against p and returns the request it sent.
func (r *recorder) call(t *testing.T, p core.Provider) *http.Request {
	t.Helper()
	_, err := p.Generate(t.Context(), &core.Request{Model: "m", Messages: []core.Message{core.User("hi")}})
	if err == nil {
		t.Fatal("expected the 401 from the recorder to surface")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if len(r.reqs) == 0 {
		t.Fatalf("no request sent: %v", err)
	}
	return r.reqs[len(r.reqs)-1]
}

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func keyFunc(key string) func(context.Context) (string, error) {
	return func(context.Context) (string, error) { return key, nil }
}
