package oidctest

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/hmac"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/go-jose/go-jose/v4"

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/netpolicy"
)

// TB is the part of [testing.TB] that an [IDP] needs, so that it also works
// in fuzz tests and in examples, where a real [testing.TB] is unavailable
// or restricted. Every [testing.TB] implements it.
type TB interface {
	Fatalf(format string, args ...any)
	Cleanup(func())
}

// Hits counts the requests an [IDP] has served.
type Hits struct {
	Discovery, JWKS, Authorize, Token int
}

type signingKey struct {
	kid  string
	alg  string
	priv crypto.Signer
}

type grant struct {
	nonce, challenge, redirect, clientID string
}

// IDP is an in-process OpenID Connect provider for tests. Create it with
// [New]; it is closed when the test ends. All methods are safe for
// concurrent use.
type IDP struct {
	t      TB
	srv    *httptest.Server
	id     string
	secret string
	now    func() time.Time

	mu        sync.Mutex
	alg       string
	keys      []*signingKey // published keys, oldest first
	current   map[string]*signingKey
	hideKid   bool
	omitKid   bool
	corrupt   bool
	tamper    func(string) string
	mods      []func(map[string]any)
	disc      func(map[string]any)
	tokenCode int
	grants    map[string]*grant
	lastAuth  url.Values
	hits      Hits
	sendIss   bool
	nextKey   int
}

// Option configures an [IDP].
type Option func(*IDP)

// WithClient sets the client ID and secret the IDP accepts. Default:
// "test-client" and "test-secret".
func WithClient(id, secret string) Option {
	return func(i *IDP) { i.id, i.secret = id, secret }
}

// WithClock sets the IDP's time source for iat, exp and auth_time.
// Default: [time.Now].
func WithClock(now func() time.Time) Option { return func(i *IDP) { i.now = now } }

// New starts an IDP on a loopback test server and closes it with the test.
// Its default signing algorithm is RS256.
func New(t TB, opts ...Option) *IDP {
	i := &IDP{
		t: t, id: "test-client", secret: "test-secret", now: time.Now,
		alg: "RS256", current: map[string]*signingKey{}, grants: map[string]*grant{},
	}
	for _, o := range opts {
		o(i)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", i.handleDiscovery)
	mux.HandleFunc("GET /jwks", i.handleJWKS)
	mux.HandleFunc("GET /authorize", i.handleAuthorize)
	mux.HandleFunc("POST /token", i.handleToken)
	mux.HandleFunc("GET /logout", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	i.srv = httptest.NewServer(mux)
	t.Cleanup(i.srv.Close)
	i.mu.Lock()
	i.rotateLocked("RS256")
	i.mu.Unlock()
	return i
}

// Issuer returns the IDP's issuer URL.
func (i *IDP) Issuer() string { return i.srv.URL }

// ClientID returns the client ID the IDP accepts.
func (i *IDP) ClientID() string { return i.id }

// ClientSecret returns the client secret the IDP accepts.
func (i *IDP) ClientSecret() string { return i.secret }

// Provider returns an [oidc.Provider] with the given ID that points at the
// IDP, allowing its loopback address.
func (i *IDP) Provider(id string) oidc.Provider {
	return oidc.Provider{
		ID: id, Issuer: i.Issuer(), ClientID: i.id, ClientSecret: i.secret,
		AllowPrivateNetwork: true,
	}
}

// NetPolicy returns the network policy a client under test needs for the
// IDP: loopback allowed and plain http allowed.
func (i *IDP) NetPolicy() netpolicy.Policy {
	return netpolicy.Policy{
		AllowPrivate: true,
		AllowHTTP:    func(string) bool { return true },
	}
}

// Hits returns the request counters.
func (i *IDP) Hits() Hits {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.hits
}

// LastAuthRequest returns the query of the latest authorization request.
func (i *IDP) LastAuthRequest() url.Values {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.lastAuth
}

// SetSigningAlg selects the algorithm for ID tokens issued from now on:
// "RS256", "ES256" or "EdDSA", or the broken "none" and "HS256" (signed with
// a known key) to test rejection.
func (i *IDP) SetSigningAlg(alg string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.alg = alg
	if _, ok := i.current[alg]; !ok && alg != "none" && alg != "HS256" {
		i.rotateLocked(alg)
	}
}

// RotateKey creates a new signing key for the current algorithm and starts
// signing with it. The old key stays in the key set unless retireOld is true.
func (i *IDP) RotateKey(retireOld bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	alg := i.alg
	if alg == "none" || alg == "HS256" {
		alg = "RS256"
	}
	old := i.current[alg]
	i.rotateLocked(alg)
	if retireOld && old != nil {
		kept := i.keys[:0]
		for _, k := range i.keys {
			if k != old {
				kept = append(kept, k)
			}
		}
		i.keys = kept
	}
}

// UnpublishKeys removes every key from the key set while the IDP keeps
// signing with its current ones, so tokens carry an unknown key.
func (i *IDP) UnpublishKeys() {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.keys = nil
}

// OmitKeyID leaves the kid header out of ID tokens issued from now on.
func (i *IDP) OmitKeyID(on bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.omitKid = on
}

// HideKeyID leaves the kid out of the published key set, as a few small
// providers do. ID tokens keep theirs unless [IDP.OmitKeyID] is set too.
func (i *IDP) HideKeyID(on bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.hideKid = on
}

// CorruptSignature flips a bit in the signature of ID tokens issued from now on.
func (i *IDP) CorruptSignature(on bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.corrupt = on
}

// TamperToken rewrites the serialized ID token just before it is returned;
// pass nil to stop. Use it to produce malformed tokens.
func (i *IDP) TamperToken(fn func(token string) string) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.tamper = fn
}

// ModifyClaims registers a function that edits the ID token claims of
// tokens issued from now on, after the defaults (iss, sub, aud, exp, iat,
// auth_time, nonce, at_hash, email, email_verified, name) are set. Delete
// or replace entries to produce bad tokens. Functions run in order of
// registration until [IDP.ResetClaims].
func (i *IDP) ModifyClaims(fn func(claims map[string]any)) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.mods = append(i.mods, fn)
}

// ResetClaims removes every function registered with [IDP.ModifyClaims].
func (i *IDP) ResetClaims() {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.mods = nil
}

// ModifyDiscovery registers a function that edits the discovery document
// before it is served; pass nil to stop.
func (i *IDP) ModifyDiscovery(fn func(doc map[string]any)) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.disc = fn
}

// FailToken makes the token endpoint answer with the given HTTP status and
// an invalid_grant error; zero restores normal behavior.
func (i *IDP) FailToken(status int) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.tokenCode = status
}

// SendIssuerParam makes the authorization redirect carry the "iss"
// parameter (RFC 9207).
func (i *IDP) SendIssuerParam(on bool) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.sendIss = on
}

// Authorize plays the browser: it requests authURL with ctx (an
// [oidc.StartResult.RedirectURL]) without following redirects and returns
// the callback URL the IDP redirected to. It fails the test when the IDP
// answers with anything but a redirect.
func (i *IDP) Authorize(ctx context.Context, authURL string) *url.URL {
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, authURL, http.NoBody)
	if err != nil {
		i.t.Fatalf("oidctest: authorize request: %v", err)
	}
	resp, err := client.Do(req)
	if err != nil {
		i.t.Fatalf("oidctest: authorize request: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusFound {
		i.t.Fatalf("oidctest: authorize answered %d, want 302", resp.StatusCode)
	}
	loc, err := resp.Location()
	if err != nil {
		i.t.Fatalf("oidctest: authorize location: %v", err)
	}
	return loc
}

// Follow plays the browser for a started flow: it authorizes and returns
// the [oidc.CallbackInput] the callback endpoint would receive, including
// the binding cookie value from start.
func (i *IDP) Follow(ctx context.Context, start *oidc.StartResult) oidc.CallbackInput {
	q := i.Authorize(ctx, start.RedirectURL).Query()
	return oidc.CallbackInput{
		State: q.Get("state"), Code: q.Get("code"), Binding: start.Binding, Issuer: q.Get("iss"),
		Error: q.Get("error"), ErrorDescription: q.Get("error_description"),
	}
}

// Mint signs claims as an ID token with the IDP's current key and
// algorithm, applying the corrupt, omit-kid and tamper settings.
func (i *IDP) Mint(claims map[string]any) string {
	i.mu.Lock()
	defer i.mu.Unlock()
	return i.mintLocked(claims)
}

func (i *IDP) rotateLocked(alg string) {
	i.nextKey++
	k := &signingKey{kid: fmt.Sprintf("key-%d", i.nextKey), alg: alg}
	var err error
	switch alg {
	case "RS256":
		k.priv, err = rsa.GenerateKey(rand.Reader, 2048)
	case "ES256":
		k.priv, err = ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	case "EdDSA":
		_, k.priv, err = ed25519.GenerateKey(rand.Reader)
	default:
		i.t.Fatalf("oidctest: unsupported algorithm %q", alg)
	}
	if err != nil {
		i.t.Fatalf("oidctest: generate %s key: %v", alg, err)
	}
	i.current[alg] = k
	i.keys = append(i.keys, k)
}

func (i *IDP) mintLocked(claims map[string]any) string {
	payload, err := json.Marshal(claims)
	if err != nil {
		i.t.Fatalf("oidctest: marshal claims: %v", err)
	}
	var tok string
	switch i.alg {
	case "none":
		tok = b64(`{"alg":"none","typ":"JWT"}`) + "." + b64(string(payload)) + "."
	case "HS256":
		head := b64(`{"alg":"HS256","typ":"JWT"}`) + "." + b64(string(payload))
		mac := hmac.New(sha256.New, []byte("oidctest-known-hmac-key"))
		mac.Write([]byte(head))
		tok = head + "." + base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	default:
		k := i.current[i.alg]
		jk := jose.JSONWebKey{Key: k.priv, KeyID: k.kid}
		if i.omitKid {
			jk.KeyID = ""
		}
		signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.SignatureAlgorithm(i.alg), Key: jk},
			(&jose.SignerOptions{}).WithType("JWT"))
		if err != nil {
			i.t.Fatalf("oidctest: new signer: %v", err)
		}
		obj, err := signer.Sign(payload)
		if err != nil {
			i.t.Fatalf("oidctest: sign: %v", err)
		}
		tok, err = obj.CompactSerialize()
		if err != nil {
			i.t.Fatalf("oidctest: serialize: %v", err)
		}
	}
	if i.corrupt {
		parts := strings.Split(tok, ".")
		if len(parts) == 3 && parts[2] != "" {
			sig, _ := base64.RawURLEncoding.DecodeString(parts[2])
			sig[len(sig)/2] ^= 0x01
			tok = parts[0] + "." + parts[1] + "." + base64.RawURLEncoding.EncodeToString(sig)
		}
	}
	if i.tamper != nil {
		tok = i.tamper(tok)
	}
	return tok
}

func b64(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (i *IDP) handleDiscovery(w http.ResponseWriter, _ *http.Request) {
	i.mu.Lock()
	i.hits.Discovery++
	doc := map[string]any{
		"issuer":                                i.srv.URL,
		"authorization_endpoint":                i.srv.URL + "/authorize",
		"token_endpoint":                        i.srv.URL + "/token",
		"jwks_uri":                              i.srv.URL + "/jwks",
		"end_session_endpoint":                  i.srv.URL + "/logout",
		"response_types_supported":              []string{"code"},
		"subject_types_supported":               []string{"public"},
		"id_token_signing_alg_values_supported": []string{"RS256", "ES256", "EdDSA"},
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"client_secret_basic", "client_secret_post"},
	}
	if i.disc != nil {
		i.disc(doc)
	}
	i.mu.Unlock()
	writeJSON(w, http.StatusOK, doc)
}

func (i *IDP) handleJWKS(w http.ResponseWriter, _ *http.Request) {
	i.mu.Lock()
	i.hits.JWKS++
	set := jose.JSONWebKeySet{}
	for _, k := range i.keys {
		kid := k.kid
		if i.hideKid {
			kid = ""
		}
		set.Keys = append(set.Keys, jose.JSONWebKey{Key: k.priv.Public(), KeyID: kid, Algorithm: k.alg, Use: "sig"})
	}
	i.mu.Unlock()
	writeJSON(w, http.StatusOK, set)
}

func (i *IDP) handleAuthorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	i.mu.Lock()
	defer i.mu.Unlock()
	i.hits.Authorize++
	i.lastAuth = q
	redirect, err := url.Parse(q.Get("redirect_uri"))
	switch {
	case q.Get("client_id") != i.id:
		http.Error(w, "unknown client", http.StatusBadRequest)
		return
	case err != nil || redirect.Host == "":
		http.Error(w, "bad redirect_uri", http.StatusBadRequest)
		return
	}
	bad := q.Get("response_type") != "code" || q.Get("code_challenge_method") != "S256" ||
		q.Get("code_challenge") == "" || q.Get("state") == "" || q.Get("nonce") == ""
	rq := redirect.Query()
	rq.Set("state", q.Get("state"))
	if i.sendIss {
		rq.Set("iss", i.srv.URL)
	}
	if bad {
		rq.Set("error", "invalid_request")
	} else {
		code := randToken()
		i.grants[code] = &grant{nonce: q.Get("nonce"), challenge: q.Get("code_challenge"), redirect: q.Get("redirect_uri"), clientID: i.id}
		rq.Set("code", code)
	}
	redirect.RawQuery = rq.Encode()
	//nolint:gosec // test provider: it redirects to the redirect_uri it was given, as an authorization server does.
	http.Redirect(w, r, redirect.String(), http.StatusFound)
}

func (i *IDP) handleToken(w http.ResponseWriter, r *http.Request) {
	_ = r.ParseForm()
	i.mu.Lock()
	defer i.mu.Unlock()
	i.hits.Token++
	fail := func(status int, code string) { writeJSON(w, status, map[string]string{"error": code}) }
	if i.tokenCode != 0 {
		fail(i.tokenCode, "invalid_grant")
		return
	}
	id, secret, ok := r.BasicAuth()
	if !ok {
		id, secret = r.PostForm.Get("client_id"), r.PostForm.Get("client_secret")
	} else if u, err := url.QueryUnescape(id); err == nil {
		id = u
		if s, err := url.QueryUnescape(secret); err == nil {
			secret = s
		}
	}
	if id != i.id || secret != i.secret {
		fail(http.StatusUnauthorized, "invalid_client")
		return
	}
	code := r.PostForm.Get("code")
	g, found := i.grants[code]
	delete(i.grants, code)
	if !found || r.PostForm.Get("grant_type") != "authorization_code" || r.PostForm.Get("redirect_uri") != g.redirect {
		fail(http.StatusBadRequest, "invalid_grant")
		return
	}
	sum := sha256.Sum256([]byte(r.PostForm.Get("code_verifier")))
	if base64.RawURLEncoding.EncodeToString(sum[:]) != g.challenge {
		fail(http.StatusBadRequest, "invalid_grant")
		return
	}
	access := randToken()
	now := i.now()
	claims := map[string]any{
		"iss": i.srv.URL, "sub": "user-1", "aud": i.id,
		"exp": now.Add(10 * time.Minute).Unix(), "iat": now.Unix(), "auth_time": now.Unix(),
		"nonce": g.nonce, "at_hash": atHash(i.alg, access),
		"email": "user@example.com", "email_verified": true, "name": "Test User",
	}
	for _, m := range i.mods {
		m(claims)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token": access, "token_type": "Bearer", "expires_in": 600,
		"id_token": i.mintLocked(claims),
	})
}

func atHash(alg, access string) string {
	if alg == "EdDSA" {
		s := sha512.Sum512([]byte(access))
		return base64.RawURLEncoding.EncodeToString(s[:32])
	}
	s := sha256.Sum256([]byte(access))
	return base64.RawURLEncoding.EncodeToString(s[:16])
}

func randToken() string {
	b := make([]byte, 24)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}
