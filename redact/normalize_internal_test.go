package redact

import (
	"strings"
	"testing"
)

func TestNormalize(t *testing.T) {
	t.Parallel()
	tests := []struct{ in, want string }{
		{"password", "password"},
		{"clientSecret", "client_secret"},
		{"APIKey", "api_key"},
		{"XApiKey", "x_api_key"},
		{"HTTPServer", "http_server"},
		{"key2Value", "key2_value"},
		{"Set-Cookie", "set_cookie"},
		{"a--b__c  d", "a_b_c_d"},
		{"_lead-and-trail_", "lead_and_trail"},
		{"http.Request.Header", "http.request.header"},
		{"a._b", "a.b"},
		{"héllo", "héllo"},
		{"", ""},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			t.Parallel()
			if got := normalize(tt.in); got != tt.want {
				t.Errorf("normalize(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

// FuzzNormalize checks that normalization is idempotent, produces no
// uppercase ASCII or separator runs, and that key matching agrees on a key
// and its normal form.
func FuzzNormalize(f *testing.F) {
	f.Add("clientSecret")
	f.Add("X-API-Key")
	f.Add("a._b..C")
	c := newConfig(nil)
	f.Fuzz(func(t *testing.T, key string) {
		n := normalize(key)
		if again := normalize(n); again != n {
			t.Errorf("normalize(%q) = %q, but normalize(%q) = %q", key, n, n, again)
		}
		if strings.ContainsAny(n, "ABCDEFGHIJKLMNOPQRSTUVWXYZ- ") || strings.Contains(n, "__") {
			t.Errorf("normalize(%q) = %q", key, n)
		}
		if c.match(key) != c.match(n) {
			t.Errorf("match(%q) = %v, match(%q) = %v", key, c.match(key), n, c.match(n))
		}
	})
}
