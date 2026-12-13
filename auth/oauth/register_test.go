package oauth_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oauth"
	"github.com/aurimasniekis/go-x/ratelimit"
)

func TestRegister(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	out, oerr := e.srv.Register(t.Context(), testIP, oauth.Registration{
		ClientName: "  My Client ", ClientURI: "https://client.example/", Scope: "read",
		RedirectURIs: []string{testRedirect, testRedirect, "com.example.cursor://callback"},
	})
	if oerr != nil {
		t.Fatal(oerr)
	}
	if !strings.HasPrefix(out.ClientID, "oauth_cl_") || out.ClientName != "My Client" || out.TokenEndpointAuthMethod != "none" ||
		len(out.RedirectURIs) != 2 || out.ClientIDIssuedAt != e.clock.Now().Unix() || out.Scope != "read" ||
		len(out.GrantTypes) != 2 || len(out.ResponseTypes) != 1 {
		t.Fatalf("unexpected registration: %+v", out)
	}
	if !e.events.has(oauth.EventClientRegistered, "") {
		t.Fatal("no audit event")
	}
	c, err := e.store.Client(t.Context(), out.ClientID)
	if err != nil || c.Name != "My Client" || !c.LastUsedAt.IsZero() {
		t.Fatalf("stored client = %+v, %v", c, err)
	}
}

func TestRegisterRejections(t *testing.T) {
	t.Parallel()
	e := newEnv(t, oauth.WithRedirectHosts("app.example.org", "*.trusted.example"))
	ok := oauth.Registration{ClientName: "c", RedirectURIs: []string{testRedirect}}
	mod := func(f func(r *oauth.Registration)) oauth.Registration {
		r := ok
		r.RedirectURIs = append([]string(nil), ok.RedirectURIs...)
		f(&r)
		return r
	}
	many := make([]string, 11)
	for i := range many {
		many[i] = "https://app.example.org/cb" + strings.Repeat("a", i)
	}
	tests := []struct {
		name string
		in   oauth.Registration
		code oauth.ErrorCode
	}{
		{"no redirect URIs", mod(func(r *oauth.Registration) { r.RedirectURIs = nil }), oauth.CodeInvalidRedirectURI},
		{"too many redirect URIs", mod(func(r *oauth.Registration) { r.RedirectURIs = many }), oauth.CodeInvalidRedirectURI},
		{"javascript scheme", mod(func(r *oauth.Registration) { r.RedirectURIs = []string{"javascript:alert(1)"} }), oauth.CodeInvalidRedirectURI},
		{"data scheme", mod(func(r *oauth.Registration) { r.RedirectURIs = []string{"data:text/html,x"} }), oauth.CodeInvalidRedirectURI},
		{"file scheme", mod(func(r *oauth.Registration) { r.RedirectURIs = []string{"file:///etc/passwd"} }), oauth.CodeInvalidRedirectURI},
		{"http non-loopback", mod(func(r *oauth.Registration) { r.RedirectURIs = []string{"http://app.example.org/cb"} }), oauth.CodeInvalidRedirectURI},
		{"fragment", mod(func(r *oauth.Registration) { r.RedirectURIs = []string{testRedirect + "#frag"} }), oauth.CodeInvalidRedirectURI},
		{"userinfo", mod(func(r *oauth.Registration) { r.RedirectURIs = []string{"https://user@app.example.org/cb"} }), oauth.CodeInvalidRedirectURI},
		{"relative", mod(func(r *oauth.Registration) { r.RedirectURIs = []string{"/cb"} }), oauth.CodeInvalidRedirectURI},
		{"host not allowed", mod(func(r *oauth.Registration) { r.RedirectURIs = []string{"https://evil.example/cb"} }), oauth.CodeInvalidRedirectURI},
		{"suffix trick", mod(func(r *oauth.Registration) { r.RedirectURIs = []string{"https://app.example.org.evil.example/cb"} }), oauth.CodeInvalidRedirectURI},
		{"wildcard apex", mod(func(r *oauth.Registration) { r.RedirectURIs = []string{"https://trusted.example/cb"} }), oauth.CodeInvalidRedirectURI},
		{"confidential method", mod(func(r *oauth.Registration) { r.TokenEndpointAuthMethod = "client_secret_basic" }), oauth.CodeInvalidClientMetadata},
		{"implicit grant", mod(func(r *oauth.Registration) { r.GrantTypes = []string{"implicit"} }), oauth.CodeInvalidClientMetadata},
		{"no code grant", mod(func(r *oauth.Registration) { r.GrantTypes = []string{"refresh_token"} }), oauth.CodeInvalidClientMetadata},
		{"token response", mod(func(r *oauth.Registration) { r.ResponseTypes = []string{"token"} }), oauth.CodeInvalidClientMetadata},
		{"http client URI", mod(func(r *oauth.Registration) { r.ClientURI = "http://client.example/" }), oauth.CodeInvalidClientMetadata},
		{"long name", mod(func(r *oauth.Registration) { r.ClientName = strings.Repeat("n", 101) }), oauth.CodeInvalidClientMetadata},
		{"control char in name", mod(func(r *oauth.Registration) { r.ClientName = "a\nb" }), oauth.CodeInvalidClientMetadata},
		{"bidi override in name", mod(func(r *oauth.Registration) { r.ClientName = "a\u202eb" }), oauth.CodeInvalidClientMetadata},
		{"unknown scope", mod(func(r *oauth.Registration) { r.Scope = "root" }), oauth.CodeInvalidClientMetadata},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			out, oerr := e.srv.Register(t.Context(), testIP, tt.in)
			if oerr == nil {
				t.Fatalf("accepted: %+v", out)
			}
			if oerr.Code != tt.code || oerr.Status != 400 {
				t.Fatalf("got %s/%d (%v), want %s/400", oerr.Code, oerr.Status, oerr, tt.code)
			}
		})
	}
	if out, oerr := e.srv.Register(t.Context(), testIP, mod(func(r *oauth.Registration) {
		r.RedirectURIs = []string{"https://x.trusted.example/cb", "http://127.0.0.1:3000/cb", "com.example.myapp://callback"}
	})); oerr != nil {
		t.Fatalf("allowed hosts refused: %v (%v)", oerr, out)
	}
}

func TestRegisterDefaultName(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	out, oerr := e.srv.Register(t.Context(), testIP, oauth.Registration{RedirectURIs: []string{testRedirect}})
	if oerr != nil || out.ClientName != "Unnamed client" {
		t.Fatalf("%+v, %v", out, oerr)
	}
}

func TestRegisterDisabled(t *testing.T) {
	t.Parallel()
	srv, err := oauth.New[grantPayload](oauth.NewMemoryStore[grantPayload](), oauth.WithIssuer(testIssuer))
	if err != nil {
		t.Fatal(err)
	}
	if _, oerr := srv.Register(t.Context(), testIP, oauth.Registration{RedirectURIs: []string{testRedirect}}); oerr == nil || oerr.Status != 404 {
		t.Fatalf("err = %v", oerr)
	}
}

func TestRegisterRateLimit(t *testing.T) {
	t.Parallel()
	clk := newClock()
	e := newEnv(t, oauth.WithLimits(oauth.Limits{Register: ratelimit.NewBucket(0.1, 2, ratelimit.WithClock(clk.Now))}))
	in := oauth.Registration{RedirectURIs: []string{testRedirect}}
	for range 2 {
		if _, oerr := e.srv.Register(t.Context(), testIP, in); oerr != nil {
			t.Fatal(oerr)
		}
	}
	_, oerr := e.srv.Register(t.Context(), testIP, in)
	if oerr == nil || oerr.Status != 429 || oerr.RetryAfter <= 0 {
		t.Fatalf("err = %v", oerr)
	}
}

func TestRegisterRateLimitSharesIPv6Prefix(t *testing.T) {
	t.Parallel()
	clk := newClock()
	e := newEnv(t, oauth.WithLimits(oauth.Limits{Register: ratelimit.NewBucket(0.1, 2, ratelimit.WithClock(clk.Now))}))
	in := oauth.Registration{RedirectURIs: []string{testRedirect}}
	for _, ip := range []string{"2001:db8:1:2::1", "2001:db8:1:2::2"} {
		if _, oerr := e.srv.Register(t.Context(), ip, in); oerr != nil {
			t.Fatal(oerr)
		}
	}
	if _, oerr := e.srv.Register(t.Context(), "2001:db8:1:2:ffff::9", in); oerr == nil || oerr.Status != 429 {
		t.Fatalf("addresses of one /64 do not share a limit: %v", oerr)
	}
}

func TestUnusedClientCapEvictsOldest(t *testing.T) {
	t.Parallel()
	e := newEnv(t, oauth.WithDCR(3))
	ctx := t.Context()
	var ids []string
	used := e.register(t)
	e.approve(t, used, testRedirect) // used clients are never evicted
	for range 4 {
		e.clock.Advance(time.Minute)
		out, oerr := e.srv.Register(ctx, testIP, oauth.Registration{RedirectURIs: []string{testRedirect}})
		if oerr != nil {
			t.Fatal(oerr)
		}
		ids = append(ids, out.ClientID)
	}
	if _, err := e.store.Client(ctx, ids[0]); !errors.Is(err, oauth.ErrNotFound) {
		t.Fatalf("oldest unused client survived: %v", err)
	}
	for _, id := range append(ids[1:], used) {
		if _, err := e.store.Client(ctx, id); err != nil {
			t.Fatalf("client %s evicted: %v", id, err)
		}
	}
	if n, _ := e.store.CountUnusedClients(ctx); n != 3 {
		t.Fatalf("unused = %d, want 3", n)
	}
	if !e.events.has(oauth.EventClientEvicted, "") {
		t.Fatal("no eviction audit event")
	}
}

func TestApprovalMarksClientUsed(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	id := e.register(t)
	if n, _ := e.store.CountUnusedClients(t.Context()); n != 1 {
		t.Fatalf("unused = %d", n)
	}
	e.approve(t, id, testRedirect)
	if n, _ := e.store.CountUnusedClients(t.Context()); n != 0 {
		t.Fatalf("unused after approval = %d", n)
	}
}

func TestNewRejectsBadOptions(t *testing.T) {
	t.Parallel()
	st := oauth.NewMemoryStore[grantPayload]()
	iss := oauth.WithIssuer(testIssuer)
	static := func(c oauth.StaticClient) oauth.Option { return oauth.WithStaticClients(c) }
	tests := []struct {
		name string
		st   oauth.Store[grantPayload]
		opts []oauth.Option
	}{
		{"nil store", nil, []oauth.Option{iss}},
		{"no issuer", st, nil},
		{"http issuer", st, []oauth.Option{oauth.WithIssuer("http://auth.example.com")}},
		{"issuer with query", st, []oauth.Option{oauth.WithIssuer("https://auth.example.com?x=1")}},
		{"issuer with fragment", st, []oauth.Option{oauth.WithIssuer("https://auth.example.com#x")}},
		{"issuer relative", st, []oauth.Option{oauth.WithIssuer("auth.example.com")}},
		{"issuer path braces", st, []oauth.Option{oauth.WithIssuer("https://auth.example.com/{x}")}},
		{"resource relative", st, []oauth.Option{iss, oauth.WithResource("/mcp")}},
		{"resource fragment", st, []oauth.Option{iss, oauth.WithResource("https://x.example/mcp#f")}},
		{"authorization endpoint", st, []oauth.Option{iss, oauth.WithAuthorizationEndpoint("ftp://x")}},
		{"negative ttl", st, []oauth.Option{iss, oauth.WithTTLs(oauth.TTLs{Code: -time.Second})}},
		{"bad scope", st, []oauth.Option{iss, oauth.WithScopes([]oauth.ScopeInfo{{Name: "a b"}})}},
		{"bad prefix", st, []oauth.Option{iss, oauth.WithTokenPrefix("Bad Prefix")}},
		{"static without uris", st, []oauth.Option{iss, static(oauth.StaticClient{ID: "a"})}},
		{"static url id", st, []oauth.Option{iss, static(oauth.StaticClient{ID: "https://a.example/x", RedirectURIs: []string{testRedirect}})}},
		{"static issued-looking id", st, []oauth.Option{iss, static(oauth.StaticClient{ID: "oauth_cl_" + strings.Repeat("A", 43), RedirectURIs: []string{testRedirect}})}},
		{"static duplicate", st, []oauth.Option{iss, oauth.WithStaticClients(
			oauth.StaticClient{ID: "a", RedirectURIs: []string{testRedirect}}, oauth.StaticClient{ID: "a", RedirectURIs: []string{testRedirect}})}},
		{"static bad redirect", st, []oauth.Option{iss, static(oauth.StaticClient{ID: "a", RedirectURIs: []string{"javascript:x"}})}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			srv, err := oauth.New(tt.st, tt.opts...)
			if !errors.Is(err, oauth.ErrInvalidOption) || srv != nil {
				t.Fatalf("New = %v, %v; want ErrInvalidOption", srv, err)
			}
		})
	}
}
