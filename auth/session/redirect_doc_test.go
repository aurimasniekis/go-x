package session_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/auth/session"
)

// TestSafeRedirectPercentEncoded pins what the SafeRedirect doc says:
// encoded spaces and UTF-8 are accepted, encoded dots, backslashes and
// control characters are not.
func TestSafeRedirectPercentEncoded(t *testing.T) {
	t.Parallel()
	for target, want := range map[string]bool{
		"/a%20b": true, "/%C3%A9": true, "/%2e%2e/x": false, "/%5Cevil": false, "/a%00b": false, "/a b": false,
	} {
		if _, ok := session.SafeRedirect(target); ok != want {
			t.Errorf("SafeRedirect(%q) ok = %v, want %v", target, ok, want)
		}
	}
}
