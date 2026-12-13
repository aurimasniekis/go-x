package oauth_test

import (
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oauth"
)

// Regression tests for the security review findings.

func TestAuthorizeRefusesRepeatedParameters(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id := e.register(t)
	base := func() url.Values {
		return url.Values{
			"response_type": {"code"}, "client_id": {id}, "redirect_uri": {testRedirect}, "scope": {"read"},
			"state": {"s"}, "code_challenge": {challenge(testVerifier)}, "code_challenge_method": {"S256"},
			"resource": {testResource},
		}
	}
	if _, oerr := e.srv.Authorize(t.Context(), testIP, oauth.AuthorizeParamsFromQuery(base())); oerr != nil {
		t.Fatalf("a clean query was refused: %v", oerr)
	}
	for _, key := range []string{
		"response_type", "client_id", "redirect_uri", "scope", "state", "code_challenge", "code_challenge_method",
	} {
		t.Run(key, func(t *testing.T) {
			t.Parallel()
			q := base()
			q.Add(key, "https://evil.example/cb")
			p := oauth.AuthorizeParamsFromQuery(q)
			if len(p.Repeated) != 1 || p.Repeated[0] != key {
				t.Fatalf("Repeated = %v, want [%s]", p.Repeated, key)
			}
			handle, oerr := e.srv.Authorize(t.Context(), testIP, p)
			if oerr == nil || handle != "" {
				t.Fatalf("accepted a repeated %s", key)
			}
			if oerr.Code != oauth.CodeInvalidRequest || oerr.Status != 400 || oerr.RedirectURL() != "" {
				t.Fatalf("error = %+v, want a direct invalid_request", oerr)
			}
		})
	}
	// The reviewer's probe: repeated redirect_uri, code_challenge and method.
	q := base()
	q.Add("redirect_uri", "https://evil.example/cb")
	q.Add("code_challenge", challenge("another-verifier-another-verifier-123456"))
	q.Add("code_challenge_method", "plain")
	if _, oerr := e.srv.Authorize(t.Context(), testIP, oauth.AuthorizeParamsFromQuery(q)); oerr == nil || oerr.RedirectURL() != "" {
		t.Fatalf("probe was accepted or redirected: %v", oerr)
	}
	// "resource" may be repeated (RFC 8707).
	q = base()
	q.Add("resource", testResource)
	if p := oauth.AuthorizeParamsFromQuery(q); len(p.Repeated) != 0 {
		t.Fatalf("resource flagged as repeated: %v", p.Repeated)
	}
}

func TestLoopbackAnyPortOnlyForIPLiterals(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, uri := range []string{
		"http://localhost/cb", "http://LOCALHOST:8080/cb", "http://127.0.0.2/cb", "http://127.1.2.3:80/cb",
		"http://[::ffff:127.0.0.1]/cb", "http://[0:0:0:0:0:0:0:1]/cb",
	} {
		if _, oerr := e.srv.Register(t.Context(), testIP, oauth.Registration{RedirectURIs: []string{uri}}); oerr == nil || oerr.Code != oauth.CodeInvalidRedirectURI {
			t.Errorf("Register(%q) = %v, want invalid_redirect_uri", uri, oerr)
		}
	}
	out, oerr := e.srv.Register(t.Context(), testIP, oauth.Registration{RedirectURIs: []string{"http://127.0.0.1/cb", "http://[::1]/cb"}})
	if oerr != nil {
		t.Fatal(oerr)
	}
	for _, uri := range []string{"http://127.0.0.1:9999/cb", "http://[::1]:9999/cb"} {
		if _, oerr := e.srv.Authorize(t.Context(), testIP, e.params(out.ClientID, uri)); oerr != nil {
			t.Errorf("Authorize(%q): %v", uri, oerr)
		}
	}
	for _, uri := range []string{"http://localhost:9999/cb", "http://127.0.0.2:9999/cb", "http://[::ffff:127.0.0.1]:9999/cb"} {
		if _, oerr := e.srv.Authorize(t.Context(), testIP, e.params(out.ClientID, uri)); oerr == nil || oerr.RedirectURL() != "" {
			t.Errorf("Authorize(%q) = %v, want a direct error", uri, oerr)
		}
	}
}

func TestPrivateUseSchemesNeedReverseDomain(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, uri := range []string{"ms-msdt:/id", "search-ms:query=x", "jar:https://x.example/!/", "a1:b", "myapp://callback"} {
		if _, oerr := e.srv.Register(t.Context(), testIP, oauth.Registration{RedirectURIs: []string{uri}}); oerr == nil || oerr.Code != oauth.CodeInvalidRedirectURI {
			t.Errorf("Register(%q) = %v, want invalid_redirect_uri", uri, oerr)
		}
	}
	if _, oerr := e.srv.Register(t.Context(), testIP, oauth.Registration{RedirectURIs: []string{"com.example.app:/oauth2redirect"}}); oerr != nil {
		t.Fatalf("a reverse-domain scheme was refused: %v", oerr)
	}
}

func TestNewRefusesUncleanURLs(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		opts []oauth.Option
	}{
		{"resource double slash", []oauth.Option{oauth.WithResource("https://x.example/a//b")}},
		{"resource dot segment", []oauth.Option{oauth.WithResource("https://x.example/a/../b")}},
		{"resource encoded dot segment", []oauth.Option{oauth.WithResource("https://x.example/a/%2e%2e/b")}},
		{"issuer dot segment", []oauth.Option{oauth.WithIssuer("https://x.example/a/./b")}},
		{"issuer trailing slash", []oauth.Option{oauth.WithIssuer("https://x.example/tenant/")}},
		{"issuer root slash", []oauth.Option{oauth.WithIssuer("https://x.example/")}},
		{"issuer space", []oauth.Option{oauth.WithIssuer("https://x.example/a b")}},
		{"issuer newline", []oauth.Option{oauth.WithIssuer("https://x.example/a\nb")}},
		{"authorization endpoint dot segment", []oauth.Option{oauth.WithAuthorizationEndpoint("https://x.example/a/../b")}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			opts := append([]oauth.Option{oauth.WithIssuer(testIssuer)}, tt.opts...)
			srv, err := oauth.New[grantPayload](oauth.NewMemoryStore[grantPayload](), opts...)
			if err == nil {
				t.Fatalf("New accepted it (and Handler would panic: %v)", srv.Handler() == nil)
			}
		})
	}
	// A resource with a trailing slash is clean, and Handler must not panic.
	srv, err := oauth.New[grantPayload](oauth.NewMemoryStore[grantPayload](), oauth.WithIssuer(testIssuer), oauth.WithResource("https://x.example/a/"))
	if err != nil {
		t.Fatal(err)
	}
	_ = srv.Handler()
}

func TestStaticClientSecretMinimumLength(t *testing.T) {
	t.Parallel()
	mk := func(secret string) error {
		_, err := oauth.New[grantPayload](oauth.NewMemoryStore[grantPayload](), oauth.WithIssuer(testIssuer),
			oauth.WithStaticClients(oauth.StaticClient{ID: "ops", RedirectURIs: []string{testRedirect}, Secret: secret}))
		return err
	}
	if err := mk("x"); err == nil {
		t.Fatal("a one byte secret was accepted")
	}
	if err := mk(strings.Repeat("a", oauth.MinStaticSecretLen-1)); err == nil {
		t.Fatal("a short secret was accepted")
	}
	if err := mk(strings.Repeat("a", oauth.MinStaticSecretLen)); err != nil {
		t.Fatalf("a long enough secret was refused: %v", err)
	}
}

func TestCodeBindingsAreCheckedBeforeTheCodeIsSpent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id := e.register(t)
	other := e.register(t)
	q := e.approve(t, id, "http://127.0.0.1:7000/cb")
	code := q.Get("code")
	ctx := t.Context()

	attempts := map[string]url.Values{
		"wrong verifier": codeForm(id, code, "http://127.0.0.1:7000/cb", "x"+testVerifier[1:]),
		"other client":   codeForm(other, code, "http://127.0.0.1:7000/cb", testVerifier),
		"other redirect": codeForm(id, code, "http://127.0.0.1:7001/cb", testVerifier),
	}
	for name, form := range attempts {
		if _, oerr := e.srv.Token(ctx, testIP, form, nil); oerr == nil || oerr.Code != oauth.CodeInvalidGrant {
			t.Fatalf("%s: %v, want invalid_grant", name, oerr)
		}
	}
	// The legitimate exchange still works and is not seen as a replay.
	if _, oerr := e.srv.Token(ctx, testIP, codeForm(id, code, "http://127.0.0.1:7000/cb", testVerifier), nil); oerr != nil {
		t.Fatalf("the legitimate exchange failed after probes: %v", oerr)
	}
	if e.events.has(oauth.EventReuseDetected, "") {
		t.Fatal("a probe with a wrong binding was counted as a replay")
	}
	// A real replay (all bindings right) still ends the grant.
	if _, oerr := e.srv.Token(ctx, testIP, codeForm(id, code, "http://127.0.0.1:7000/cb", testVerifier), nil); oerr == nil {
		t.Fatal("replay accepted")
	}
	if !e.events.has(oauth.EventReuseDetected, "code") {
		t.Fatal("replay not detected")
	}
}

func TestGrantForAnotherResourceMintsNoTokens(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	moved, err := oauth.New[grantPayload](e.store, oauth.WithIssuer(testIssuer), oauth.WithResource("https://other.example/mcp"),
		oauth.WithScopes([]oauth.ScopeInfo{{Name: "read"}, {Name: "write"}}), oauth.WithDCR(0), oauth.WithClock(e.clock.Now))
	if err != nil {
		t.Fatal(err)
	}
	id := e.register(t)
	q := e.approve(t, id, testRedirect)
	// The resource was changed after the grant: no tokens are minted for it.
	if _, oerr := moved.Token(t.Context(), testIP, codeForm(id, q.Get("code"), testRedirect, testVerifier), nil); oerr == nil || oerr.Code != oauth.CodeInvalidGrant {
		t.Fatalf("code: %v, want invalid_grant", oerr)
	}
	// Same for a refresh token issued under the old resource.
	id2, tok := e.tokens(t)
	if _, oerr := moved.Token(t.Context(), testIP, refreshForm(id2, tok.RefreshToken), nil); oerr == nil || oerr.Code != oauth.CodeInvalidGrant {
		t.Fatalf("refresh: %v, want invalid_grant", oerr)
	}
}

func TestMetadataDocumentCache(t *testing.T) { //nolint:paralleltest // subtests share one document server and its hit counter
	ms := newMetadataServer(t)
	valid := func(id string) string {
		return `{"client_id":"` + id + `","client_name":"C","redirect_uris":["` + testRedirect + `"]}`
	}
	setup := func(path, cacheControl string) string {
		id := ms.URL + path
		d := jsonDoc(valid(id))
		d.cacheControl = cacheControl
		ms.set(path, d)
		return id
	}
	hits := func() int {
		ms.mu.Lock()
		defer ms.mu.Unlock()
		return ms.hits
	}
	// Each case has its own server so that hit counts do not mix.
	t.Run("positive", func(t *testing.T) {
		e := newEnv(t, oauth.WithMetadataDocuments(ms.policy()))
		id := setup("/pos.json", "")
		before := hits()
		for range 5 {
			if _, oerr := e.srv.Authorize(t.Context(), testIP, e.params(id, testRedirect)); oerr != nil {
				t.Fatal(oerr)
			}
		}
		if n := hits() - before; n != 1 {
			t.Fatalf("5 authorizations made %d fetches, want 1", n)
		}
		e.clock.Advance(time.Minute + time.Second)
		if _, oerr := e.srv.Authorize(t.Context(), testIP, e.params(id, testRedirect)); oerr != nil {
			t.Fatal(oerr)
		}
		if n := hits() - before; n != 2 {
			t.Fatalf("%d fetches after the default TTL, want 2", n)
		}
	})
	t.Run("max-age capped", func(t *testing.T) {
		e := newEnv(t, oauth.WithMetadataDocuments(ms.policy()))
		id := setup("/cap.json", "max-age=86400")
		before := hits()
		e.srv.Authorize(t.Context(), testIP, e.params(id, testRedirect)) //nolint:errcheck // only the fetch count matters
		e.clock.Advance(4 * time.Minute)
		e.srv.Authorize(t.Context(), testIP, e.params(id, testRedirect)) //nolint:errcheck // only the fetch count matters
		if n := hits() - before; n != 1 {
			t.Fatalf("%d fetches within the cap, want 1", n)
		}
		e.clock.Advance(2 * time.Minute)
		e.srv.Authorize(t.Context(), testIP, e.params(id, testRedirect)) //nolint:errcheck // only the fetch count matters
		if n := hits() - before; n != 2 {
			t.Fatalf("%d fetches past the 5 minute cap, want 2", n)
		}
	})
	t.Run("no-store", func(t *testing.T) {
		e := newEnv(t, oauth.WithMetadataDocuments(ms.policy()))
		for _, cc := range []string{"no-store", "max-age=0", "no-cache"} {
			id := setup("/nostore.json", cc)
			before := hits()
			for range 3 {
				if _, oerr := e.srv.Authorize(t.Context(), testIP, e.params(id, testRedirect)); oerr != nil {
					t.Fatal(oerr)
				}
			}
			if n := hits() - before; n != 3 {
				t.Fatalf("%s: %d fetches, want 3 (not cached)", cc, n)
			}
		}
	})
	t.Run("negative", func(t *testing.T) {
		e := newEnv(t, oauth.WithMetadataDocuments(ms.policy()))
		id := ms.URL + "/bad.json"
		ms.set("/bad.json", jsonDoc("{"))
		before := hits()
		for range 4 {
			if _, oerr := e.srv.Authorize(t.Context(), testIP, e.params(id, testRedirect)); oerr == nil {
				t.Fatal("a bad document was accepted")
			}
		}
		if n := hits() - before; n != 1 {
			t.Fatalf("%d fetches for a bad document, want 1", n)
		}
		// A fixed document is picked up once the negative entry expires.
		ms.set("/bad.json", jsonDoc(valid(id)))
		e.clock.Advance(31 * time.Second)
		if _, oerr := e.srv.Authorize(t.Context(), testIP, e.params(id, testRedirect)); oerr != nil {
			t.Fatalf("fixed document refused after the negative TTL: %v", oerr)
		}
	})
}

func TestMetadataDocumentConcurrentFetchCap(t *testing.T) {
	t.Parallel()
	ms := newMetadataServer(t)
	ms.gate, ms.entered = make(chan struct{}), make(chan struct{}, 64)
	e := newEnv(t, oauth.WithMetadataDocuments(ms.policy()))
	var wg sync.WaitGroup
	const inflight = 8
	for i := range inflight {
		wg.Go(func() {
			id := ms.URL + "/slow" + string(rune('a'+i)) + ".json"
			e.srv.Authorize(t.Context(), "198.51.100."+string(rune('1'+i/2)), e.params(id, testRedirect)) //nolint:errcheck // the document does not exist; only the slot matters
		})
	}
	for range inflight {
		<-ms.entered // every slot is now held by a blocked fetch
	}
	_, oerr := e.srv.Authorize(t.Context(), testIP, e.params(ms.URL+"/one-too-many.json", testRedirect))
	if oerr == nil || oerr.Code != oauth.CodeTemporarilyUnavailable || oerr.Status != 429 || oerr.RetryAfter <= 0 || oerr.RedirectURL() != "" {
		t.Fatalf("over the cap: %+v, want a direct 429 with Retry-After", oerr)
	}
	close(ms.gate)
	wg.Wait()
}

func TestMetadataFetchesInFlightPerAddress(t *testing.T) {
	t.Parallel()
	ms := newMetadataServer(t)
	ms.gate, ms.entered = make(chan struct{}), make(chan struct{}, 64)
	e := newEnv(t, oauth.WithMetadataDocuments(ms.policy()))
	var wg sync.WaitGroup
	for i := range 2 {
		wg.Go(func() {
			e.srv.Authorize(t.Context(), testIP, e.params(ms.URL+"/slow"+string(rune('a'+i))+".json", testRedirect)) //nolint:errcheck // only the slot matters
		})
	}
	for range 2 {
		<-ms.entered
	}
	// The same address is out of fetches, though 6 slots are free...
	_, oerr := e.srv.Authorize(t.Context(), testIP, e.params(ms.URL+"/third.json", testRedirect))
	if oerr == nil || oerr.Code != oauth.CodeTemporarilyUnavailable || oerr.Status != 429 {
		t.Fatalf("third fetch from one address: %+v, want 429", oerr)
	}
	// ...and another address still gets a slot.
	ms.set("/other.json", jsonDoc(`{"client_id":"`+ms.URL+`/other.json","client_name":"C","redirect_uris":["`+testRedirect+`"]}`))
	done := make(chan *oauth.Error, 1)
	go func() {
		_, oerr := e.srv.Authorize(t.Context(), "198.51.100.77", e.params(ms.URL+"/other.json", testRedirect))
		done <- oerr
	}()
	<-ms.entered
	close(ms.gate)
	if oerr := <-done; oerr != nil {
		t.Fatalf("other address: %v", oerr)
	}
	wg.Wait()
}

func TestMetadataJunkDoesNotEvictCachedClients(t *testing.T) {
	t.Parallel()
	ms := newMetadataServer(t)
	e := newEnv(t, oauth.WithMetadataDocuments(ms.policy()))
	id := ms.URL + "/good.json"
	ms.set("/good.json", jsonDoc(`{"client_id":"`+id+`","client_name":"C","redirect_uris":["`+testRedirect+`"]}`))
	for i := range 300 { // more failing URLs than the whole cache holds
		e.srv.Authorize(t.Context(), "198.51.100."+strconv.Itoa(i%250), e.params(ms.URL+"/junk"+strconv.Itoa(i)+".json", testRedirect)) //nolint:errcheck // junk
	}
	ms.mu.Lock()
	before := ms.hits
	ms.mu.Unlock()
	for range 5 {
		if _, oerr := e.srv.Authorize(t.Context(), testIP, e.params(id, testRedirect)); oerr != nil {
			t.Fatal(oerr)
		}
	}
	ms.mu.Lock()
	n := ms.hits - before
	ms.mu.Unlock()
	if n != 1 {
		t.Fatalf("5 authorizations made %d fetches after junk, want 1", n)
	}
}

func TestMemoryStoreBoundsPendingRequests(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.store.MaxRequests = 2
	id := e.register(t)
	for range 2 {
		if _, oerr := e.srv.Authorize(t.Context(), testIP, e.params(id, testRedirect)); oerr != nil {
			t.Fatal(oerr)
		}
	}
	_, oerr := e.srv.Authorize(t.Context(), testIP, e.params(id, testRedirect))
	if oerr == nil || oerr.Code != oauth.CodeTemporarilyUnavailable || oerr.Status != 429 {
		t.Fatalf("over the bound: %+v, want 429", oerr)
	}
	// Expired requests make room again.
	e.clock.Advance(11 * time.Minute)
	if _, oerr := e.srv.Authorize(t.Context(), testIP, e.params(id, testRedirect)); oerr != nil {
		t.Fatalf("after expiry: %v", oerr)
	}
}
