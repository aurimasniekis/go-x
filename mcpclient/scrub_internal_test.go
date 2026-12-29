package mcpclient

import (
	"errors"
	"net/url"
	"testing"
)

func TestScrubURLs(t *testing.T) {
	t.Parallel()
	quoted := func(u string) string {
		return (&url.Error{Op: "Post", URL: u, Err: errors.New("connection refused")}).Error()
	}
	const cut = `Post "https://example.com/…": connection refused`
	tests := []struct{ name, in, want string }{
		{"empty", "", ""},
		{"no address", "connection refused 10.0.0.1:443", "connection refused 10.0.0.1:443"},
		{"host only", "get https://example.com: status 404", "get https://example.com: status 404"},
		{"host and port", quoted("https://example.com:8443"), quoted("https://example.com:8443")},
		{"root path", quoted("https://example.com/"), quoted("https://example.com/")},
		{"parenthesized", "bad (http://example.com:80) here", "bad (http://example.com:80) here"},
		{"path", quoted("https://example.com/secret"), cut},
		{"query", quoted("https://example.com?key=secret"), cut},
		{"fragment", quoted("https://example.com#secret"), cut},
		{"user information", quoted("https://secret:secret@example.com"), cut},
		{"user information with at", quoted("https://a@secret@example.com/"), cut},
		{"scheme case", quoted("HtTpS://example.com/secret"), `Post "HtTpS://example.com/…": connection refused`},
		{"other scheme", "dial wss://example.com/secret: eof", "dial wss://example.com/…: eof"},
		{"ipv6", quoted("http://[2001:db8::1]:8080/secret"), `Post "http://[2001:db8::1]:8080/…": connection refused`},
		{"ipv6 host only", quoted("http://[::1]"), quoted("http://[::1]")},
		{"ipv6 unquoted", "at http://[::1]/secret, then", "at http://[::1]/…, then"},
		{"path characters", quoted(`https://example.com/a'b),c;d e"secret\"secret\`), cut},
		{"quote in query", quoted(`https://example.com/?q=" secret`), cut},
		{"newline in path", quoted("https://example.com/a\nsecret"), cut},
		{"quoted twice", `log "Post \"https://example.com/a\\\" secret\": eof"`, `log "Post \"https://example.com/…\": eof"`},
		{"unterminated quote", `Post "https://example.com/a secret`, `Post "https://example.com/…`},
		{"unquoted characters", `fetch https://example.com/a'b),c;d"secret failed`, "fetch https://example.com/… failed"},
		{"address in query", "https://example.com/?next=https://other.example/secret done", "https://example.com/… done"},
		{
			"several",
			`Get "https://example.com/secret": redirect to http://other.example:81/secret?x=secret failed, see https://docs.example`,
			`Get "https://example.com/…": redirect to http://other.example:81/… failed, see https://docs.example`,
		},
		{"port not a number", "dial https://user:secret/x@example.com failed", "dial https://… failed"},
		{
			"unparsable location",
			`Post "https://example.com/secret": failed to parse Location header "/secret%zz": parse "/secret%zz": invalid URL escape "%zz"`,
			`Post "https://example.com/…": failed to parse Location header …`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := scrubURLs(tt.in); got != tt.want {
				t.Errorf("scrubURLs(%q)\n got %q\nwant %q", tt.in, got, tt.want)
			}
		})
	}
}
