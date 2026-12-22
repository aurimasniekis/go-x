package oauth

import (
	"errors"
	"strings"
	"testing"
)

func TestParseRedirectURI(t *testing.T) {
	t.Parallel()
	hosts := []string{"app.example.org", "*.trusted.example"}
	tests := []struct {
		name  string
		uri   string
		hosts []string
		ok    bool
	}{
		{"https", "https://app.example.org/cb", nil, true},
		{"https with port and query", "https://app.example.org:8443/cb?x=1", nil, true},
		{"https loopback", "https://127.0.0.1/cb", hosts, true},
		{"http localhost refused", "http://localhost:3000/cb", nil, false},
		{"http localhost uppercase refused", "http://LOCALHOST/cb", nil, false},
		{"http 127.0.0.1", "http://127.0.0.1:3000/cb", nil, true},
		{"http 127.0.0.2 refused", "http://127.0.0.2/cb", nil, false},
		{"http 127.9.9.9 refused", "http://127.9.9.9/cb", nil, false},
		{"http mapped loopback refused", "http://[::ffff:127.0.0.1]/cb", nil, false},
		{"http long ipv6 loopback refused", "http://[0:0:0:0:0:0:0:1]/cb", nil, false},
		{"http ipv6 loopback", "http://[::1]:3000/cb", nil, true},
		{"private-use scheme", "com.example.cursor://callback", nil, true},
		{"private-use scheme without dot", "cursor://anysphere.cursor/callback", nil, false},
		{"msdt handler", "ms-msdt:/id", nil, false},
		{"search-ms handler", "search-ms:query=x", nil, false},
		{"jar scheme", "jar:https://x.example/!/", nil, false},
		{"alphanumeric scheme", "a1:b", nil, false},
		{"private-use scheme without host", "com.example.app:/oauth2redirect", nil, true},
		{"allowed host", "https://app.example.org/cb", hosts, true},
		{"allowed wildcard", "https://x.trusted.example/cb", hosts, true},
		{"empty", "", nil, false},
		{"relative", "/cb", nil, false},
		{"scheme-relative", "//app.example.org/cb", nil, false},
		{"no scheme", "app.example.org/cb", nil, false},
		{"http non-loopback", "http://app.example.org/cb", nil, false},
		{"http lookalike", "http://localhost.evil.example/cb", nil, false},
		{"http 127 lookalike", "http://127.0.0.1.evil.example/cb", nil, false},
		{"http 0.0.0.0", "http://0.0.0.0/cb", nil, false},
		{"http private ip", "http://10.0.0.1/cb", nil, false},
		{"javascript", "javascript:alert(1)", nil, false},
		{"javascript mixed case", "JavaScript:alert(1)", nil, false},
		{"data", "data:text/html;base64,AAAA", nil, false},
		{"vbscript", "vbscript:x", nil, false},
		{"file", "file:///etc/passwd", nil, false},
		{"blob", "blob:https://x.example/uuid", nil, false},
		{"ftp", "ftp://x.example/", nil, false},
		{"drive letter", "c:\\temp", nil, false},
		{"single letter scheme", "c://x", nil, false},
		{"bare scheme", "myapp:", nil, false},
		{"fragment", "https://app.example.org/cb#x", nil, false},
		{"empty fragment", "https://app.example.org/cb#", nil, false},
		{"userinfo", "https://user:pw@app.example.org/cb", nil, false},
		{"no host", "https:///cb", nil, false},
		{"space", "https://app.example.org/c b", nil, false},
		{"tab", "https://app.example.org/c\tb", nil, false},
		{"newline", "https://app.example.org/cb\n", nil, false},
		{"backslash", "https://app.example.org\\@evil.example/cb", nil, false},
		{"non-ascii", "https://app.example.org/cb\u00e9", nil, false},
		{"nul", "https://app.example.org/cb\x00", nil, false},
		{"too long", "https://app.example.org/" + strings.Repeat("a", 2048), nil, false},
		{"host not allowed", "https://evil.example/cb", hosts, false},
		{"allow-list suffix trick", "https://app.example.org.evil.example/cb", hosts, false},
		{"allow-list prefix trick", "https://evilapp.example.org/cb", hosts, false},
		{"wildcard apex", "https://trusted.example/cb", hosts, false},
		{"wildcard lookalike", "https://xtrusted.example/cb", hosts, false},
		{"bad percent escape", "https://app.example.org/%zz", nil, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			u, err := parseRedirectURI(tt.uri, tt.hosts, false)
			if (err == nil) != tt.ok {
				t.Fatalf("parseRedirectURI(%q) = %v, want ok=%v", tt.uri, err, tt.ok)
			}
			if err != nil {
				if !errors.Is(err, ErrInvalidRedirectURI) {
					t.Fatalf("error %v does not wrap ErrInvalidRedirectURI", err)
				}
				if tt.uri != "" && strings.Contains(err.Error(), tt.uri) {
					t.Fatalf("error repeats the URI: %v", err)
				}
				return
			}
			if u == nil {
				t.Fatal("nil URL without an error")
			}
		})
	}
}

func TestMatchRedirectURI(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		registered []string
		requested  string
		want       bool
	}{
		{"exact", []string{"https://app.example.org/cb"}, "https://app.example.org/cb", true},
		{"one of many", []string{"https://a.example/cb", "https://b.example/cb"}, "https://b.example/cb", true},
		{"private-use scheme exact", []string{"com.example.app://x/cb"}, "com.example.app://x/cb", true},
		{"trailing slash", []string{"https://app.example.org/cb"}, "https://app.example.org/cb/", false},
		{"different case host", []string{"https://app.example.org/cb"}, "https://APP.example.org/cb", false},
		{"added query", []string{"https://app.example.org/cb"}, "https://app.example.org/cb?x=1", false},
		{"different scheme", []string{"https://app.example.org/cb"}, "http://app.example.org/cb", false},
		{"https port is identity", []string{"https://app.example.org/cb"}, "https://app.example.org:444/cb", false},
		{"nothing registered", nil, "https://app.example.org/cb", false},
		{"invalid requested", []string{"javascript:x"}, "javascript:x", false},
		{"loopback any port", []string{"http://127.0.0.1/cb"}, "http://127.0.0.1:51234/cb", true},
		{"loopback same port", []string{"http://127.0.0.1:5000/cb"}, "http://127.0.0.1:5000/cb", true},
		{"loopback registered port is ignored", []string{"http://127.0.0.1:5000/cb"}, "http://127.0.0.1:5001/cb", true},
		{"loopback registered port, none requested", []string{"http://127.0.0.1:5000/cb"}, "http://127.0.0.1/cb", true},
		{"loopback ipv6 registered port is ignored", []string{"http://[::1]:5000/cb"}, "http://[::1]:5001/cb", true},
		{"loopback ipv6", []string{"http://[::1]/cb"}, "http://[::1]:8080/cb", true},
		{"localhost is not any-port", []string{"http://localhost/cb"}, "http://localhost:9999/cb", false},
		{"localhost is refused even when exact", []string{"http://localhost/cb"}, "http://localhost/cb", false},
		{"127.0.0.2 not any-port", []string{"http://127.0.0.2/cb"}, "http://127.0.0.2:9999/cb", false},
		{"mapped loopback not any-port", []string{"http://[::ffff:127.0.0.1]/cb"}, "http://[::ffff:127.0.0.1]:9999/cb", false},
		{"loopback host literal differs", []string{"http://127.0.0.1/cb"}, "http://localhost:8080/cb", false},
		{"loopback path differs", []string{"http://127.0.0.1/cb"}, "http://127.0.0.1:8080/other", false},
		{"loopback query differs", []string{"http://127.0.0.1/cb"}, "http://127.0.0.1:8080/cb?x=1", false},
		{"loopback to https registered", []string{"https://127.0.0.1/cb"}, "http://127.0.0.1:8080/cb", false},
		{"https loopback port not ignored", []string{"https://localhost/cb"}, "https://localhost:8443/cb", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := matchRedirectURI(tt.registered, tt.requested, false); got != tt.want {
				t.Fatalf("matchRedirectURI(%q, %q) = %v, want %v", tt.registered, tt.requested, got, tt.want)
			}
		})
	}
}

func TestCanonicalResource(t *testing.T) {
	t.Parallel()
	tests := []struct {
		in, want string
		ok       bool
	}{
		{"https://mcp.example.com/mcp", "https://mcp.example.com/mcp", true},
		{"HTTPS://MCP.Example.COM:443/mcp", "https://mcp.example.com/mcp", true},
		{"http://localhost:80/x", "http://localhost/x", true},
		{"https://mcp.example.com:8443/mcp", "https://mcp.example.com:8443/mcp", true},
		{"https://[::1]:8443/mcp", "https://[::1]:8443/mcp", true},
		{"https://mcp.example.com/mcp/", "https://mcp.example.com/mcp/", true},
		{"/mcp", "", false},
		{"mcp.example.com", "", false},
		{"https://mcp.example.com/mcp#f", "", false},
		{"https://u@mcp.example.com/mcp", "", false},
		{"urn:x:y", "", false},
		{"", "", false},
	}
	for _, tt := range tests {
		got, ok := canonicalResource(tt.in)
		if ok != tt.ok || got != tt.want {
			t.Errorf("canonicalResource(%q) = %q, %v; want %q, %v", tt.in, got, ok, tt.want, tt.ok)
		}
	}
}

func TestParseMetadataDocument(t *testing.T) {
	t.Parallel()
	const id = "https://client.example/meta.json"
	good := `{"client_id":"` + id + `","client_name":"X","redirect_uris":["https://app.example.org/cb"]}`
	if c, err := parseMetadataDocument(id, []byte(good), nil, false); err != nil || c.id != id || c.source != SourceMetadata {
		t.Fatalf("good document: %+v, %v", c, err)
	}
	for _, body := range []string{"", "null", "[]", "1", `{"client_id":"x"}`, `{"client_id":"` + id + `"}`} {
		if _, err := parseMetadataDocument(id, []byte(body), nil, false); err == nil {
			t.Errorf("accepted %q", body)
		}
	}
}

func TestVerifierAndChallengeShapes(t *testing.T) {
	t.Parallel()
	// RFC 7636 appendix B test vector.
	const verifier = "dBjftJeZ4CVP-mB92K27uhbUJU1p1r_wW1gFWFOEjXk"
	const challenge = "E9Melhoa2OwvFrEMTJguCHaoeK1t8URWbuGJSstw-cM"
	if got := pkceChallenge(verifier); got != challenge {
		t.Fatalf("pkceChallenge = %q, want %q", got, challenge)
	}
	if !verifierRE.MatchString(verifier) || !challengeRE.MatchString(challenge) {
		t.Fatal("RFC 7636 vector rejected by the shape checks")
	}
}

func FuzzParseRedirectURI(f *testing.F) {
	for _, s := range []string{"https://app.example.org/cb", "http://127.0.0.1:1/cb", "myapp://cb", "javascript:x", "", "https://a#b", "http://[::1]/"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		u, err := parseRedirectURI(raw, nil, false)
		if err != nil {
			if !errors.Is(err, ErrInvalidRedirectURI) {
				t.Fatalf("error does not wrap ErrInvalidRedirectURI: %v", err)
			}
			if matchRedirectURI([]string{raw}, raw, false) {
				t.Fatalf("an invalid URI matches itself: %q", raw)
			}
			return
		}
		if deniedSchemes[strings.ToLower(u.Scheme)] || u.Fragment != "" || u.User != nil || strings.Contains(raw, "#") {
			t.Fatalf("accepted unsafe URI %q", raw)
		}
		if u.Scheme == "http" && !isLoopbackHost(u.Hostname()) {
			t.Fatalf("accepted non-loopback http URI %q", raw)
		}
		if len(raw) > maxRedirectURILen {
			t.Fatalf("accepted a %d byte URI", len(raw))
		}
		for i := range len(raw) {
			if raw[i] <= 0x20 || raw[i] >= 0x7f || raw[i] == '\\' {
				t.Fatalf("accepted %q with byte %#x", raw, raw[i])
			}
		}
		if !matchRedirectURI([]string{raw}, raw, false) {
			t.Fatalf("a valid URI does not match itself: %q", raw)
		}
	})
}

func FuzzParseMetadataDocument(f *testing.F) {
	const id = "https://client.example/meta.json"
	f.Add([]byte(`{"client_id":"` + id + `","redirect_uris":["https://app.example.org/cb"]}`))
	f.Add([]byte(`{"client_secret":"x"}`))
	f.Add([]byte("{"))
	f.Fuzz(func(t *testing.T, body []byte) {
		c, err := parseMetadataDocument(id, body, nil, false)
		if err != nil {
			return
		}
		if c.id != id || len(c.uris) == 0 || len(c.uris) > maxRedirectURIs || c.name == "" {
			t.Fatalf("accepted an unusable document: %+v", c)
		}
		for _, u := range c.uris {
			if _, err := parseRedirectURI(u, nil, false); err != nil {
				t.Fatalf("accepted redirect URI %q: %v", u, err)
			}
		}
	})
}
