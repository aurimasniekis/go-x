package netpolicy_test

import (
	"errors"
	"net/url"
	"testing"

	"github.com/aurimasniekis/go-x/netpolicy"
)

func TestPolicyCheckURL(t *testing.T) {
	t.Parallel()

	dev := netpolicy.Policy{AllowHTTP: func(host string) bool { return host == "localhost" }}
	tests := []struct {
		name   string
		policy netpolicy.Policy
		url    string
		want   error
	}{
		{"https name", netpolicy.Policy{}, "https://idp.example.com/.well-known/openid-configuration", nil},
		{"https upper-case scheme", netpolicy.Policy{}, "HTTPS://idp.example.com/", nil},
		{"https port", netpolicy.Policy{}, "https://idp.example.com:8443/", nil},
		{"https public v4", netpolicy.Policy{}, "https://93.184.215.14/", nil},
		{"https public v6", netpolicy.Policy{}, "https://[2606:4700::1111]/", nil},
		{"http refused", netpolicy.Policy{}, "http://idp.example.com/", netpolicy.ErrScheme},
		{"http allowed for host", dev, "http://localhost:8080/", nil},
		{"http other host", dev, "http://idp.example.com/", netpolicy.ErrScheme},
		{"ftp", dev, "ftp://localhost/", netpolicy.ErrScheme},
		{"file", netpolicy.Policy{}, "file:///etc/hosts", netpolicy.ErrInvalidURL},
		{"no scheme", netpolicy.Policy{}, "//idp.example.com/", netpolicy.ErrScheme},
		{"relative", netpolicy.Policy{}, "/path", netpolicy.ErrInvalidURL},
		{"opaque", netpolicy.Policy{}, "https:idp.example.com", netpolicy.ErrInvalidURL},
		{"user info", netpolicy.Policy{}, "https://user:pw@idp.example.com/", netpolicy.ErrInvalidURL},
		{"user only", netpolicy.Policy{}, "https://idp.example.com@evil.example/", netpolicy.ErrInvalidURL},
		{"empty host with port", netpolicy.Policy{}, "https://:443/", netpolicy.ErrInvalidURL},
		{"port zero", netpolicy.Policy{}, "https://idp.example.com:0/", netpolicy.ErrInvalidURL},
		{"port too large", netpolicy.Policy{}, "https://idp.example.com:65536/", netpolicy.ErrInvalidURL},
		{"loopback literal", netpolicy.Policy{}, "https://127.0.0.1/", netpolicy.ErrBlockedAddress},
		{"loopback v6 literal", netpolicy.Policy{}, "https://[::1]:8443/", netpolicy.ErrBlockedAddress},
		{"mapped literal", netpolicy.Policy{}, "https://[::ffff:169.254.169.254]/", netpolicy.ErrBlockedAddress},
		{"zone literal", netpolicy.Policy{}, "https://[fe80::1%25eth0]/", netpolicy.ErrBlockedAddress},
		{"loopback allowed private", netpolicy.Policy{AllowPrivate: true}, "https://127.0.0.1/", nil},
		{"unspecified even when private allowed", netpolicy.Policy{AllowPrivate: true}, "https://0.0.0.0/", netpolicy.ErrBlockedAddress},
		{"http scheme checked before address", netpolicy.Policy{}, "http://127.0.0.1/", netpolicy.ErrScheme},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			u, err := url.Parse(tc.url)
			if err != nil {
				t.Fatalf("url.Parse(%q): %v", tc.url, err)
			}
			err = tc.policy.CheckURL(u)
			if tc.want == nil {
				if err != nil {
					t.Fatalf("CheckURL(%q) = %v, want nil", tc.url, err)
				}
				return
			}
			if !errors.Is(err, tc.want) {
				t.Fatalf("CheckURL(%q) = %v, want %v", tc.url, err, tc.want)
			}
		})
	}
}

func TestPolicyCheckURLNil(t *testing.T) {
	t.Parallel()

	if err := (netpolicy.Policy{}).CheckURL(nil); !errors.Is(err, netpolicy.ErrInvalidURL) {
		t.Fatalf("CheckURL(nil) = %v, want ErrInvalidURL", err)
	}
}

func TestPolicyCheckURLHidesSecrets(t *testing.T) {
	t.Parallel()

	u, err := url.Parse("http://alice:hunter2@idp.example.com/hook?token=s3cret")
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []netpolicy.Policy{{}, {AllowHTTP: func(string) bool { return true }}} {
		err := p.CheckURL(u)
		if err == nil {
			t.Fatal("CheckURL accepted a URL with user information")
		}
		assertNoSecrets(t, err)
	}
}
