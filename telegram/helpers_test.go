package telegram_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/telegram"
)

// fakeToken returns a well-formed bot token built at run time, so secret
// scanners have no literal to flag.
func fakeToken() string {
	return "123456:" + strings.Repeat("Ab9_-", 7)
}

// fakeSecret returns the secret part of fakeToken.
func fakeSecret() string {
	_, s, _ := strings.Cut(fakeToken(), ":")
	return s
}

// recorded is one request the fake transport received.
type recorded struct {
	Method string
	Path   string
	Header http.Header
	Body   []byte
}

// fakeRT is an http.RoundTripper that answers from a function and records
// every request. It never touches the network.
type fakeRT struct {
	mu   sync.Mutex
	reqs []recorded
	// answer builds the response; when nil, every request gets
	// {"ok":true,"result":<result>}.
	answer func(r *http.Request, body []byte) (*http.Response, error)
	result string
}

func (f *fakeRT) RoundTrip(r *http.Request) (*http.Response, error) {
	var body []byte
	if r.Body != nil {
		body, _ = io.ReadAll(r.Body)
		_ = r.Body.Close()
	}
	f.mu.Lock()
	f.reqs = append(f.reqs, recorded{Method: r.Method, Path: r.URL.Path, Header: r.Header.Clone(), Body: body})
	f.mu.Unlock()
	if f.answer == nil {
		return respond(http.StatusOK, `{"ok":true,"result":`+f.result+"}"), nil
	}
	return f.answer(r, body)
}

func (f *fakeRT) requests() []recorded {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]recorded(nil), f.reqs...)
}

func (f *fakeRT) reset() {
	f.mu.Lock()
	f.reqs = f.reqs[:0]
	f.mu.Unlock()
}

// respond builds a response with a JSON body.
func respond(status int, body string) *http.Response {
	return &http.Response{
		StatusCode:    status,
		Header:        http.Header{"Content-Type": {"application/json"}},
		Body:          io.NopCloser(strings.NewReader(body)),
		ContentLength: int64(len(body)),
	}
}

// newClient returns a client for fakeToken that sends through rt.
func newClient(tb testing.TB, rt http.RoundTripper, opts ...telegram.Option) *telegram.Client {
	tb.Helper()
	opts = append([]telegram.Option{telegram.WithHTTPClient(&http.Client{Transport: rt})}, opts...)
	c, err := telegram.New(fakeToken(), opts...)
	if err != nil {
		tb.Fatalf("New: %v", err)
	}
	return c
}

// jsonEqual reports whether two JSON documents are equal as values.
func jsonEqual(tb testing.TB, got []byte, want string) bool {
	tb.Helper()
	var g, w any
	if err := json.Unmarshal(got, &g); err != nil {
		tb.Fatalf("request body is not JSON: %v: %s", err, got)
	}
	if err := json.Unmarshal([]byte(want), &w); err != nil {
		tb.Fatalf("want is not JSON: %v", err)
	}
	gb, _ := json.Marshal(g)
	wb, _ := json.Marshal(w)
	return bytes.Equal(gb, wb)
}

// assertNoSecret fails when s contains the token or its secret part.
func assertNoSecret(tb testing.TB, s string, extra ...string) {
	tb.Helper()
	for _, secret := range append([]string{fakeToken(), fakeSecret()}, extra...) {
		if strings.Contains(s, secret) {
			tb.Fatalf("text contains a secret: %q", s)
		}
	}
}
