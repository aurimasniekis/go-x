package webhook

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/url"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/netpolicy"
)

func TestPatterns(t *testing.T) {
	t.Parallel()
	tests := []struct {
		pattern, typ string
		valid, match bool
	}{
		{"*", "user.created", true, true},
		{"user.created", "user.created", true, true},
		{"user.created", "user.deleted", true, false},
		{"user.*", "user.created", true, true},
		{"user.*", "user.email.changed", true, true},
		{"user.*", "user", true, false},
		{"user.*", "users.created", true, false},
		{"a.b.*", "a.b.c", true, true},
		{"", "a", false, false},
		{"user*", "user.created", false, false},
		{"*.created", "user.created", false, false},
		{".*", "a", false, false},
		{"a..b", "a", false, false},
		{"a b", "a", false, false},
	}
	for _, tt := range tests {
		if got := validPattern(tt.pattern); got != tt.valid {
			t.Errorf("validPattern(%q) = %v", tt.pattern, got)
		}
		if tt.valid && matches(tt.pattern, tt.typ) != tt.match {
			t.Errorf("matches(%q, %q) = %v", tt.pattern, tt.typ, !tt.match)
		}
	}
}

func FuzzPatterns(f *testing.F) {
	f.Add("user.*", "user.created")
	f.Add("*", "a")
	f.Add("a.b", "a.b")
	f.Fuzz(func(t *testing.T, p, typ string) {
		if !validPattern(p) || !validType(typ) {
			return
		}
		if matches(p, typ) && p != "*" && p != typ && (len(p) < 3 || p[len(p)-2:] != ".*" || len(typ) < len(p) || typ[:len(p)-1] != p[:len(p)-1]) {
			t.Errorf("matches(%q, %q)", p, typ)
		}
		if validType(p) && !matches(p, p) {
			t.Errorf("%q does not match itself", p)
		}
	})
}

type timeoutError struct{}

func (timeoutError) Error() string   { return "i/o timeout" }
func (timeoutError) Timeout() bool   { return true }
func (timeoutError) Temporary() bool { return true }

func TestErrorClass(t *testing.T) {
	t.Parallel()
	wrap := func(err error) error {
		return &url.Error{Op: "Post", URL: "https://example.com/?token=hidden", Err: err}
	}
	tests := []struct {
		err  error
		want string
	}{
		{wrap(&net.OpError{Op: "dial", Err: netpolicy.ErrBlockedAddress}), "address not allowed"},
		{wrap(&net.OpError{Op: "dial", Err: &net.DNSError{Name: "example.com"}}), "dns lookup failed"},
		{wrap(&tls.CertificateVerificationError{Err: errors.New("unknown authority")}), "tls certificate not trusted"},
		{wrap(timeoutError{}), "timeout"},
		{wrap(context.DeadlineExceeded), "timeout"},
		{wrap(&net.OpError{Op: "dial", Err: errors.New("refused")}), "connection failed"},
		{wrap(errors.New(`malformed HTTP response "hidden"`)), "request failed"},
	}
	for _, tt := range tests {
		if got := errorClass(tt.err); got != tt.want {
			t.Errorf("errorClass(%v) = %q, want %q", tt.err, got, tt.want)
		}
	}
}

func TestRetryAfter(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	tests := map[string]time.Duration{
		"":                              0,
		"soon":                          0,
		"-5":                            0,
		"120":                           2 * time.Minute,
		"999999999999999":               365 * 24 * time.Hour,
		"Fri, 02 Jan 2026 03:05:05 GMT": time.Minute,
		"Fri, 02 Jan 2026 03:00:00 GMT": 0,
	}
	for in, want := range tests {
		if got := retryAfter(in, now); got != want {
			t.Errorf("retryAfter(%q) = %v, want %v", in, got, want)
		}
	}
}
