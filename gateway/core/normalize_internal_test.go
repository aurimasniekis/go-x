package gateway

import (
	"net/url"
	"strings"
	"testing"
)

func TestParseAuthority(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, in string
		def      uint16
		host     string // "" means refused
		port     uint16
		ip       bool
	}{
		{"name", "Example.COM", 443, "example.com", 443, false},
		{"trailing dot", "example.com.:8443", 443, "example.com", 8443, false},
		{"punycode", "xn--bcher-kva.example", 80, "xn--bcher-kva.example", 80, false},
		{"underscore", "_srv.example.com:1", 0, "_srv.example.com", 1, false},
		{"ipv4", "192.0.2.1:80", 0, "192.0.2.1", 80, true},
		{"ipv6", "[2001:DB8:0:0::1]:443", 0, "2001:db8::1", 443, true},
		{"ipv6 no port", "[::1]", 80, "::1", 80, true},
		{"empty", "", 80, "", 0, false},
		{"dot", ".", 80, "", 0, false},
		{"two dots", "example.com..", 80, "", 0, false},
		{"empty label", "a..b", 80, "", 0, false},
		{"leading dot", ".example.com", 80, "", 0, false},
		{"hyphen", "-a.example", 80, "", 0, false},
		{"userinfo", "user@example.com", 80, "", 0, false},
		{"percent", "ex%61mple.com", 80, "", 0, false},
		{"unicode", "exämple.com", 80, "", 0, false},
		{"fullwidth dot", "example。com", 80, "", 0, false},
		{"space", "example.com ", 80, "", 0, false},
		{"nul", "example.com\x00.evil", 80, "", 0, false},
		{"slash", "example.com/x", 80, "", 0, false},
		{"backslash", "example.com\\x", 80, "", 0, false},
		{"short ipv4", "127.1", 80, "", 0, false},
		{"decimal ipv4", "2130706433", 80, "", 0, false},
		{"hex ipv4", "0x7f000001", 80, "", 0, false},
		{"hex octet", "127.0.0.0x1", 80, "", 0, false},
		{"octal ipv4", "0177.0.0.1", 80, "", 0, false},
		{"number last label", "foo.1", 80, "", 0, false},
		{"bare ipv6", "::1", 80, "", 0, false},
		{"mapped ipv4", "[::ffff:127.0.0.1]:80", 0, "", 0, false},
		{"zone", "[fe80::1%25eth0]:80", 0, "", 0, false},
		{"ipv4 in brackets", "[127.0.0.1]:80", 0, "", 0, false},
		{"open bracket", "[::1", 80, "", 0, false},
		{"after bracket", "[::1]x", 80, "", 0, false},
		{"port zero", "example.com:0", 80, "", 0, false},
		{"port leading zero", "example.com:0443", 80, "", 0, false},
		{"port too large", "example.com:65536", 80, "", 0, false},
		{"port sign", "example.com:+80", 80, "", 0, false},
		{"port empty", "example.com:", 80, "", 0, false},
		{"port required", "example.com", 0, "", 0, false},
		{"long label", strings.Repeat("a", 64) + ".com", 80, "", 0, false},
		{"long name", strings.Repeat("a.", 127) + "com", 80, "", 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseAuthority(tt.in, tt.def)
			if tt.host == "" {
				if err == nil {
					t.Fatalf("parseAuthority(%q) = %+v, want a refusal", tt.in, got)
				}
				return
			}
			if want := (authority{tt.host, tt.port, tt.ip}); err != nil || got != want {
				t.Fatalf("parseAuthority(%q) = %+v, %v; want %+v", tt.in, got, err, want)
			}
		})
	}
}

func TestParseTarget(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, in    string
		path, query string // path "" means refused
	}{
		{"root", "/", "/", ""},
		{"plain", "/a/b.c/d-e_f~g", "/a/b.c/d-e_f~g", ""},
		{"trailing slash", "/a/", "/a/", ""},
		{"query kept as is", "/a?x=%2f..&y=a/../b?", "/a", "x=%2f..&y=a/../b?"},
		{"unreserved decoded", "/%61dmin/%7e%2Dx", "/admin/~-x", ""},
		{"escapes upper cased", "/a%3ab%c3%a9", "/a%3Ab%C3%A9", ""},
		{"disallowed encoded", "/a|b{c}\"<>^`", "/a%7Cb%7Bc%7D%22%3C%3E%5E%60", ""},
		{"sub-delims kept", "/a:@!$&'()*+,;=[]", "/a:@!$&'()*+,;=[]", ""},
		{"double encoding stays", "/%252e%252e/x", "/%252e%252e/x", ""},
		{"dots in a name", "/..a/b../...", "/..a/b../...", ""},
		{"relative", "a/b", "", ""},
		{"asterisk", "*", "", ""},
		{"empty", "", "", ""},
		{"dot segment", "/a/./b", "", ""},
		{"dot dot", "/a/../b", "", ""},
		{"dot dot at end", "/a/..", "", ""},
		{"encoded dots", "/a/%2e%2E/b", "", ""},
		{"half encoded dots", "/a/.%2e", "", ""},
		{"dots with parameter", "/a/..;x=1/b", "", ""},
		{"encoded parameter", "/a/..%3B/b", "", ""},
		{"encoded slash", "/a%2Fb/../c", "", ""},
		{"encoded slash alone", "/a%2fb", "", ""},
		{"backslash", "/a\\..\\b", "", ""},
		{"encoded backslash", "/a%5cb", "", ""},
		{"empty segment", "/a//b", "", ""},
		{"leading empty segment", "//a", "", ""},
		{"nul", "/a%00", "", ""},
		{"encoded newline", "/a%0d%0aHost:x", "", ""},
		{"delete", "/a%7f", "", ""},
		{"overlong slash", "/a%c0%afb", "", ""},
		{"overlong dot", "/%c0%ae%c0%ae/x", "", ""},
		{"bad escape", "/a%zz", "", ""},
		{"short escape", "/a%2", "", ""},
		{"percent at end", "/a%", "", ""},
		{"space", "/a b", "", ""},
		{"control", "/a\tb", "", ""},
		{"raw unicode", "/é", "", ""},
		{"fragment", "/a#b", "", ""},
		{"fragment in query", "/a?x#b", "", ""},
		{"space in query", "/a?x y", "", ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := parseTarget(tt.in)
			if tt.path == "" {
				if err == nil {
					t.Fatalf("parseTarget(%q) = %+v, want a refusal", tt.in, got)
				}
				return
			}
			if err != nil || got.path != tt.path || got.query != tt.query {
				t.Fatalf("parseTarget(%q) = %q ? %q, %v; want %q ? %q", tt.in, got.path, got.query, err, tt.path, tt.query)
			}
		})
	}
}

func FuzzParseTarget(f *testing.F) {
	for _, s := range []string{"/", "/a/b?c=d", "/%2e%2e/", "/a%2Fb/../c", "/..;/x", "/%c0%af", "/a|b", "//x"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		got, err := parseTarget(in)
		if err != nil {
			return
		}
		// What is sent is what was judged: net/url must not re-encode it.
		u := &url.URL{Scheme: "https", Host: "example.com", Path: got.decoded, RawPath: got.path}
		if u.EscapedPath() != got.path {
			t.Fatalf("parseTarget(%q): sent path %q, judged %q", in, u.EscapedPath(), got.path)
		}
		again, err := parseTarget(got.path + "?" + got.query)
		if err != nil || again.path != got.path || again.query != got.query {
			t.Fatalf("parseTarget(%q) is not stable: %q, then %q (%v)", in, got.path, again.path, err)
		}
		if strings.Contains(got.decoded, "//") || strings.ContainsAny(got.decoded, "\\\x00\r\n") {
			t.Fatalf("parseTarget(%q) = %q", in, got.decoded)
		}
		for s := range strings.SplitSeq(got.decoded, "/") {
			if s == "." || s == ".." {
				t.Fatalf("parseTarget(%q) kept a dot segment: %q", in, got.decoded)
			}
		}
	})
}

func FuzzParseAuthority(f *testing.F) {
	for _, s := range []string{"example.com:443", "[::1]:80", "127.1", "A.b.", "0x7f.1", "a:0"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, in string) {
		got, err := parseAuthority(in, 443)
		if err != nil {
			return
		}
		again, err := parseAuthority(got.string(0), 0)
		if err != nil || again != got {
			t.Fatalf("parseAuthority(%q) = %+v, then %+v (%v)", in, got, again, err)
		}
		if got.host != strings.ToLower(got.host) || strings.HasSuffix(got.host, ".") {
			t.Fatalf("parseAuthority(%q) = %+v", in, got)
		}
	})
}

func BenchmarkParseTarget(b *testing.B) {
	for b.Loop() {
		if _, err := parseTarget("/repos/owner/name/git/refs/heads%2Dx?per_page=100"); err != nil {
			b.Fatal(err)
		}
	}
}
