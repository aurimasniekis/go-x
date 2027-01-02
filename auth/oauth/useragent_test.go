package oauth_test

import (
	"crypto/x509"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/auth/oauth"
	"github.com/aurimasniekis/go-x/netpolicy"
)

func TestMetadataUserAgent(t *testing.T) {
	t.Parallel()
	got := make(chan string, 1)
	var id string
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got <- r.UserAgent()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"client_id":"` + id + `","redirect_uris":["` + testRedirect + `"]}`))
	}))
	t.Cleanup(ts.Close)
	id = ts.URL + "/client.json"
	allow := netpolicy.Policy{AllowPrivate: true, ExtraRoots: []*x509.Certificate{ts.Certificate()}}
	fetch := func(t *testing.T, opts ...oauth.Option) string {
		t.Helper()
		e := newEnv(t, opts...)
		if _, oerr := e.srv.Authorize(t.Context(), testIP, e.params(id, testRedirect)); oerr != nil {
			t.Fatal(oerr)
		}
		return <-got
	}
	longest := strings.Repeat("a", 256)
	for _, ua := range []string{"example-auth/1.0 (+https://auth.example.com)", longest} {
		if sent := fetch(t, oauth.WithMetadataDocuments(allow), oauth.WithMetadataUserAgent(ua)); sent != ua {
			t.Errorf("User-Agent = %q, want %q", sent, ua)
		}
	}
	if sent := fetch(t, oauth.WithMetadataDocuments(allow)); !strings.HasPrefix(sent, "Go-http-client/") {
		t.Errorf("default User-Agent = %q", sent)
	}
	// The policy's checks of the dialed address stay under the header.
	e := newEnv(t, oauth.WithMetadataUserAgent("example-auth"))
	if _, oerr := e.srv.Authorize(t.Context(), testIP, e.params(id, testRedirect)); oerr == nil {
		t.Error("a loopback address was fetched under the default policy")
	}
	if len(got) != 0 {
		t.Error("the server got a request")
	}
}

func TestMetadataUserAgentRefused(t *testing.T) {
	t.Parallel()
	tests := []struct{ name, ua string }{
		{"empty", ""},
		{"too long", strings.Repeat("a", 257)},
		{"line break", "a\r\nX-Other: b"},
		{"tab", "a\tb"},
		{"delete", "a\x7f"},
		{"not ASCII", "caf\xc3\xa9"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, extra := range []oauth.Option{oauth.WithIgnoreUnknownScopes(), oauth.WithoutMetadataDocuments()} {
				_, err := oauth.New(oauth.NewMemoryStore[grantPayload](),
					oauth.WithIssuer(testIssuer), oauth.WithMetadataUserAgent(tc.ua), extra)
				if !errors.Is(err, oauth.ErrInvalidOption) {
					t.Fatalf("New = %v, want ErrInvalidOption", err)
				}
			}
		})
	}
}
