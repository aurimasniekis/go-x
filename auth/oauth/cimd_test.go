package oauth_test

import (
	"crypto/x509"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/auth/oauth"
	"github.com/aurimasniekis/go-x/netpolicy"
)

// metadataServer serves client metadata documents over TLS on a loopback
// address and returns the policy that lets the server fetch them.
type metadataServer struct {
	*httptest.Server
	mu   sync.Mutex
	docs map[string]doc
	hits int
	// gate, when set, blocks every request after announcing it on entered.
	gate    chan struct{}
	entered chan struct{}
}

type doc struct {
	status       int
	contentType  string
	cacheControl string
	body         string
}

func newMetadataServer(t *testing.T) *metadataServer {
	t.Helper()
	m := &metadataServer{docs: map[string]doc{}}
	m.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m.mu.Lock()
		d, ok := m.docs[r.URL.Path]
		m.hits++
		m.mu.Unlock()
		if m.gate != nil {
			m.entered <- struct{}{}
			<-m.gate
		}
		if !ok {
			http.NotFound(w, r)
			return
		}
		if d.cacheControl != "" {
			w.Header().Set("Cache-Control", d.cacheControl)
		}
		if d.contentType != "" {
			w.Header().Set("Content-Type", d.contentType)
		}
		if d.status != 0 {
			w.WriteHeader(d.status)
		}
		_, _ = w.Write([]byte(d.body))
	}))
	t.Cleanup(m.Close)
	return m
}

func (m *metadataServer) set(path string, d doc) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.docs[path] = d
}

func (m *metadataServer) policy() netpolicy.Policy {
	return netpolicy.Policy{AllowPrivate: true, ExtraRoots: []*x509.Certificate{m.Certificate()}}
}

func jsonDoc(body string) doc { return doc{contentType: "application/json", body: body} }

func TestMetadataDocumentClient(t *testing.T) {
	t.Parallel()
	ms := newMetadataServer(t)
	id := ms.URL + "/client.json"
	ms.set("/client.json", jsonDoc(`{"client_id":"`+id+`","client_name":"Doc Client","client_uri":"https://client.example/",
		"redirect_uris":["`+testRedirect+`","http://127.0.0.1/cb"],"token_endpoint_auth_method":"none",
		"grant_types":["authorization_code","refresh_token"],"response_types":["code"],"unknown_field":1}`))
	e := newEnv(t, oauth.WithMetadataDocuments(ms.policy()))

	handle, oerr := e.srv.Authorize(t.Context(), testIP, e.params(id, testRedirect))
	if oerr != nil {
		t.Fatal(oerr)
	}
	req, err := e.srv.Request(t.Context(), handle)
	if err != nil || req.ClientName != "Doc Client" || req.ClientSource != oauth.SourceMetadata || req.ClientURI != "https://client.example/" {
		t.Fatalf("request = %+v, %v", req, err)
	}
	// The whole flow works for a metadata client without any stored client.
	q := e.approve(t, id, "http://127.0.0.1:7777/cb")
	if _, oerr := e.srv.Token(t.Context(), testIP, codeForm(id, q.Get("code"), "http://127.0.0.1:7777/cb", testVerifier), nil); oerr != nil {
		t.Fatal(oerr)
	}
	// A redirect URI that the document does not list is refused, not redirected.
	_, oerr = e.srv.Authorize(t.Context(), testIP, e.params(id, "https://evil.example/cb"))
	if oerr == nil || oerr.RedirectURL() != "" {
		t.Fatalf("err = %v", oerr)
	}
}

func TestMetadataDocumentRejections(t *testing.T) { //nolint:paralleltest // subtests share a server that caps concurrent fetches
	ms := newMetadataServer(t)
	valid := func(id string) string {
		return `{"client_id":"` + id + `","client_name":"C","redirect_uris":["` + testRedirect + `"]}`
	}
	cases := []struct {
		name string
		path string
		d    func(id string) doc
	}{
		{"id mismatch", "/mismatch.json", func(string) doc { return jsonDoc(valid("https://other.example/x")) }},
		{"not json type", "/text.json", func(id string) doc { return doc{contentType: "text/html", body: valid(id)} }},
		{"not an object", "/array.json", func(string) doc { return jsonDoc("[]") }},
		{"garbage", "/garbage.json", func(string) doc { return jsonDoc("{") }},
		{"client secret", "/secret.json", func(id string) doc {
			return jsonDoc(`{"client_id":"` + id + `","client_secret":"s","redirect_uris":["` + testRedirect + `"]}`)
		}},
		{"jwks", "/jwks.json", func(id string) doc {
			return jsonDoc(`{"client_id":"` + id + `","jwks_uri":"https://x.example/k","redirect_uris":["` + testRedirect + `"]}`)
		}},
		{"confidential method", "/auth.json", func(id string) doc {
			return jsonDoc(`{"client_id":"` + id + `","token_endpoint_auth_method":"client_secret_basic","redirect_uris":["` + testRedirect + `"]}`)
		}},
		{"no redirects", "/none.json", func(id string) doc { return jsonDoc(`{"client_id":"` + id + `"}`) }},
		{"bad redirect", "/badredirect.json", func(id string) doc {
			return jsonDoc(`{"client_id":"` + id + `","redirect_uris":["javascript:alert(1)"]}`)
		}},
		{"wrong field type", "/types.json", func(id string) doc {
			return jsonDoc(`{"client_id":"` + id + `","redirect_uris":"x"}`)
		}},
		{"too large", "/large.json", func(id string) doc {
			return jsonDoc(`{"client_id":"` + id + `","client_name":"` + strings.Repeat("a", 40<<10) + `"}`)
		}},
		{"server error", "/error.json", func(id string) doc { return doc{status: 500, contentType: "application/json", body: valid(id)} }},
		{"redirect response", "/redirect.json", func(string) doc { return doc{status: 302} }},
		{"missing", "/missing.json", nil},
	}
	e := newEnv(t, oauth.WithMetadataDocuments(ms.policy()))
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// Sequential: the server caps concurrent metadata fetches.
			id := ms.URL + tc.path
			if tc.d != nil {
				ms.set(tc.path, tc.d(id))
			}
			handle, oerr := e.srv.Authorize(t.Context(), testIP, e.params(id, testRedirect))
			if oerr == nil || handle != "" {
				t.Fatalf("accepted: %q", handle)
			}
			if oerr.RedirectURL() != "" || oerr.Status != 400 {
				t.Fatalf("unsafe error: %+v", oerr)
			}
			if strings.Contains(oerr.Description, ms.URL) || strings.Contains(oerr.Description, "127.0.0.1") {
				t.Fatalf("error leaks the fetch target: %q", oerr.Description)
			}
		})
	}
}

func TestMetadataDocumentClientIDShapes(t *testing.T) {
	t.Parallel()
	ms := newMetadataServer(t)
	e := newEnv(t, oauth.WithMetadataDocuments(ms.policy()))
	for _, id := range []string{
		ms.URL, ms.URL + "/", ms.URL + "/a?x=1", ms.URL + "/a#f", ms.URL + "/a/../b", ms.URL + "/./a", ms.URL + "/%2e%2e/a",
		"https://user@" + strings.TrimPrefix(ms.URL, "https://") + "/a", ms.URL + "/a b", ms.URL + "/a\\b",
		"https://" + strings.Repeat("a", 2000) + ".example/x",
	} {
		if _, oerr := e.srv.Authorize(t.Context(), testIP, e.params(id, testRedirect)); oerr == nil {
			t.Errorf("client_id %q accepted", id)
		}
	}
	ms.mu.Lock()
	defer ms.mu.Unlock()
	if ms.hits != 0 {
		t.Fatalf("%d fetches for malformed client IDs, want 0", ms.hits)
	}
}

func TestMetadataDocumentsRespectNetworkPolicy(t *testing.T) {
	t.Parallel()
	ms := newMetadataServer(t)
	id := ms.URL + "/client.json"
	ms.set("/client.json", jsonDoc(`{"client_id":"`+id+`","redirect_uris":["`+testRedirect+`"]}`))
	// The default policy refuses loopback destinations (SSRF protection).
	e := newEnv(t)
	if _, oerr := e.srv.Authorize(t.Context(), testIP, e.params(id, testRedirect)); oerr == nil {
		t.Fatal("a metadata document on a loopback address was fetched under the default policy")
	}
	ms.mu.Lock()
	hits := ms.hits
	ms.mu.Unlock()
	if hits != 0 {
		t.Fatalf("server was contacted %d times", hits)
	}
}

func TestMetadataDocumentsCanBeDisabled(t *testing.T) {
	t.Parallel()
	ms := newMetadataServer(t)
	id := ms.URL + "/client.json"
	ms.set("/client.json", jsonDoc(`{"client_id":"`+id+`","redirect_uris":["`+testRedirect+`"]}`))
	e := newEnv(t, oauth.WithMetadataDocuments(ms.policy()), oauth.WithoutMetadataDocuments())
	if _, oerr := e.srv.Authorize(t.Context(), testIP, e.params(id, testRedirect)); oerr == nil {
		t.Fatal("metadata document accepted while disabled")
	}
	if e.srv.Metadata().ClientIDMetadataDocumentSupported {
		t.Fatal("metadata advertises documents while disabled")
	}
	ms.mu.Lock()
	defer ms.mu.Unlock()
	if ms.hits != 0 {
		t.Fatal("fetched while disabled")
	}
}

func TestMetadataDocumentRedirectHostPolicy(t *testing.T) {
	t.Parallel()
	ms := newMetadataServer(t)
	id := ms.URL + "/client.json"
	ms.set("/client.json", jsonDoc(`{"client_id":"`+id+`","redirect_uris":["https://evil.example/cb"]}`))
	e := newEnv(t, oauth.WithMetadataDocuments(ms.policy()), oauth.WithRedirectHosts("app.example.org"))
	if _, oerr := e.srv.Authorize(t.Context(), testIP, e.params(id, "https://evil.example/cb")); oerr == nil {
		t.Fatal("redirect host allow-list ignored for metadata documents")
	}
}
