package credential_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/audit"
	credential "github.com/aurimasniekis/go-x/credential/core"
	"github.com/aurimasniekis/go-x/credential/core/credentialtest"
)

type received struct {
	mu   sync.Mutex
	list []string
}

func (r *received) add(s string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.list = append(r.list, s)
}

func (r *received) all() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.list...)
}

// upstream is a TLS server that accepts only "Bearer "+want.
func upstream(t *testing.T, want string, seen *received) *httptest.Server {
	t.Helper()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		seen.add(r.Header.Get("Authorization") + " " + string(body))
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "/", http.StatusFound)
			return
		}
		if r.Header.Get("Authorization") != "Bearer "+want {
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = io.WriteString(w, "no")
			return
		}
		_, _ = io.WriteString(w, "ok")
	}))
	t.Cleanup(srv.Close)
	return srv
}

func client(t *testing.T, srv *httptest.Server, p credential.Provider) *http.Client {
	t.Helper()
	bd := binding(p)
	bd.Hosts = []string{"127.0.0.1"}
	b := newBroker(t, []credential.Binding{bd})
	return &http.Client{Transport: b.Transport("acme", "api", srv.Client().Transport)}
}

func TestTransportRetriesOnce(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		secrets []string
		body    func() io.Reader
		status  int
		sent    []string
	}{
		{name: "no body", secrets: []string{"v1", "v2"}, status: 200, sent: []string{"Bearer v1 ", "Bearer v2 "}},
		{
			name: "replayable body", secrets: []string{"v1", "v2"}, status: 200,
			body: func() io.Reader { return strings.NewReader("data") },
			sent: []string{"Bearer v1 data", "Bearer v2 data"},
		},
		{
			name: "body that cannot be replayed", secrets: []string{"v1", "v2"}, status: 401,
			body: func() io.Reader { return io.LimitReader(strings.NewReader("data"), 4) },
			sent: []string{"Bearer v1 data"},
		},
		{name: "no newer version", secrets: []string{"v1"}, status: 401, sent: []string{"Bearer v1 "}},
		{name: "newer also refused", secrets: []string{"v1", "v0", "v2"}, status: 401, sent: []string{"Bearer v1 ", "Bearer v0 "}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var sent received
			srv := upstream(t, "v2", &sent)
			var body io.Reader
			if tt.body != nil {
				body = tt.body()
			}
			req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, srv.URL, body)
			if err != nil {
				t.Fatal(err)
			}
			res, err := client(t, srv, credentialtest.New(tt.secrets...)).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = res.Body.Close() }()
			answer, err := io.ReadAll(res.Body)
			if err != nil || res.StatusCode != tt.status || len(answer) == 0 {
				t.Errorf("status = %d, body %q, %v", res.StatusCode, answer, err)
			}
			if got := sent.all(); strings.Join(got, "|") != strings.Join(tt.sent, "|") {
				t.Errorf("sent %q, want %q", got, tt.sent)
			}
			if req.Header.Get("Authorization") != "" || res.Request.Header.Get("Authorization") != "" {
				t.Error("the caller can see the secret")
			}
		})
	}
}

func TestTransportStaticDoesNotRetry(t *testing.T) {
	t.Parallel()
	var sent received
	srv := upstream(t, "other", &sent)
	res, err := client(t, srv, credential.Static("v1")).Do(newRequest(t, srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized || len(sent.all()) != 1 {
		t.Errorf("status %d, sent %d", res.StatusCode, len(sent.all()))
	}
}

// markedBase is a base transport that is easy to see in printed output.
type markedBase struct {
	http.RoundTripper
	mark string
}

// Printing the transport must not follow its pointers: a verb that does not suit
// one makes fmt read what it points at, such as base while requests use it.
func TestTransportPrintsOnlyWhatItIs(t *testing.T) {
	t.Parallel()
	b := newBroker(t, []credential.Binding{binding(credential.Static(secret))})
	rt := b.Transport("acme", "api", &markedBase{mark: "inside-base"})
	const want = "credential.Transport"
	for _, verb := range []string{"%v", "%+v", "%#v", "%s", "%q", "%x", "%d"} {
		if got := fmt.Sprintf(verb, rt); got != want {
			t.Errorf("%s = %q, want %q", verb, got, want)
		}
	}
	var out bytes.Buffer
	slog.New(slog.NewTextHandler(&out, nil)).Info("v", "v", rt)
	fmt.Fprintf(&out, "%+v", http.Client{Transport: rt})
	if got := out.String(); !strings.Contains(got, "v="+want) || !strings.Contains(got, "Transport:"+want+" ") {
		t.Errorf("output = %q", got)
	}

	// The documented limit: in an unexported field fmt cannot call Format.
	got := fmt.Sprintf("%s", struct{ rt http.RoundTripper }{rt})
	if !strings.Contains(got, "acme api") || strings.Contains(got, "inside-base") {
		t.Errorf("unexported field = %q", got)
	}
}

func TestTransportDoesNotFollowRedirects(t *testing.T) {
	t.Parallel()
	var sent received
	srv := upstream(t, "v1", &sent)
	c := client(t, srv, credential.Static("v1"))
	res, err := c.Do(newRequest(t, srv.URL+"/redirect"))
	if err == nil {
		_ = res.Body.Close()
	}
	if !errors.Is(err, credential.ErrRedirect) || len(sent.all()) != 1 {
		t.Errorf("error %v, sent %d", err, len(sent.all()))
	}
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err = c.Do(newRequest(t, srv.URL+"/redirect"))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusFound {
		t.Errorf("status %d", res.StatusCode)
	}
}

type closeRecorder struct {
	io.Reader
	closed bool
}

func (c *closeRecorder) Close() error { c.closed = true; return nil }

type roundTripper func(*http.Request) (*http.Response, error)

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func roundTrip(t *testing.T, base http.RoundTripper, req *http.Request) (int, error) {
	t.Helper()
	b := newBroker(t, []credential.Binding{binding(credential.Static(secret))})
	res, err := b.Transport("acme", "api", base).RoundTrip(req)
	if err != nil {
		return 0, err
	}
	_ = res.Body.Close()
	return res.StatusCode, nil
}

func TestTransportErrors(t *testing.T) {
	t.Parallel()
	body := &closeRecorder{Reader: strings.NewReader("x")}
	req := newRequest(t, "https://evil.example.net/")
	req.Body = body
	if _, err := roundTrip(t, nil, req); !errors.Is(err, credential.ErrHostNotBound) || !body.closed {
		t.Errorf("refused: %v, body closed %t", err, body.closed)
	}

	down := errors.New("down")
	base := roundTripper(func(*http.Request) (*http.Response, error) { return nil, down })
	if _, err := roundTrip(t, base, newRequest(t, "https://api.example.com/")); !errors.Is(err, down) {
		t.Errorf("base error: %v", err)
	}
}

func TestTransportKeeps401WithoutAnotherSend(t *testing.T) {
	t.Parallel()
	sends := 0
	refused := roundTripper(func(*http.Request) (*http.Response, error) {
		sends++
		return &http.Response{StatusCode: http.StatusUnauthorized, Body: http.NoBody}, nil
	})
	send := func(b *credential.Broker, req *http.Request) {
		t.Helper()
		sends = 0
		res, err := b.Transport("acme", "api", refused).RoundTrip(req)
		if err != nil {
			t.Fatal(err)
		}
		_ = res.Body.Close()
		if res.StatusCode != http.StatusUnauthorized || sends != 1 {
			t.Errorf("status %d, sends %d", res.StatusCode, sends)
		}
	}
	withBody := func(body func() (io.ReadCloser, error)) *http.Request {
		req := newRequest(t, "https://api.example.com/")
		req.Body = io.NopCloser(strings.NewReader("x"))
		req.GetBody = body
		return req
	}
	refreshable := func(opts ...credential.Option) *credential.Broker {
		return newBroker(t, []credential.Binding{binding(credentialtest.New("v1", "v2"))}, opts...)
	}

	// GetBody fails.
	send(refreshable(), withBody(func() (io.ReadCloser, error) { return nil, errors.New("gone") }))

	// A use that will not be sent is not recorded.
	var events audit.MemorySink
	static := newBroker(t, []credential.Binding{binding(credential.Static(secret))},
		credential.WithAudit(audit.New(&events)))
	send(static, newRequest(t, "https://api.example.com/"))
	if n := events.Len(); n != 2 { // one use, one refusal by the upstream
		t.Errorf("events = %d, want 2", n)
	}

	// The second use cannot be recorded, so the reopened body is closed.
	records := 0
	sink := audit.SinkFunc(func(context.Context, audit.Event) error {
		if records++; records > 2 {
			return errors.New("disk full")
		}
		return nil
	})
	again := &closeRecorder{Reader: strings.NewReader("x")}
	send(refreshable(credential.WithAudit(audit.New(sink))),
		withBody(func() (io.ReadCloser, error) { return again, nil }))
	if !again.closed {
		t.Error("reopened body not closed")
	}

	// The binding is removed while the request is out.
	b := refreshable()
	gone := roundTripper(func(*http.Request) (*http.Response, error) {
		if err := b.Replace(t.Context(), nil); err != nil {
			t.Error(err)
		}
		return &http.Response{StatusCode: http.StatusUnauthorized, Body: http.NoBody}, nil
	})
	res, err := b.Transport("acme", "api", gone).RoundTrip(newRequest(t, "https://api.example.com/"))
	if err != nil {
		t.Fatal(err)
	}
	_ = res.Body.Close()
	if res.StatusCode != http.StatusUnauthorized {
		t.Errorf("status %d", res.StatusCode)
	}
}
