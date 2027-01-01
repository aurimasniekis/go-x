package credential_test

import (
	"encoding/base64"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"sync"
	"testing"

	credential "github.com/aurimasniekis/go-x/credential/core"
)

func TestAttachAllowedHosts(t *testing.T) {
	t.Parallel()
	b := newBroker(t, []credential.Binding{binding(credential.Static(secret))})
	for _, target := range []string{
		"https://api.example.com/v1",
		"https://API.Example.COM/v1",
		"https://api.example.com:8443/v1",
		"https://eu.files.example.com/x",
		"https://192.0.2.7/",
		"https://[2001:db8::1]:444/",
	} {
		req := newRequest(t, target)
		done, err := b.Attach(t.Context(), "acme", "api", req)
		if err != nil {
			t.Errorf("%s: %v", target, err)
			continue
		}
		done(http.StatusOK)
		if got := req.Header.Get("Authorization"); got != "Bearer "+secret {
			t.Errorf("%s: Authorization = %q", target, got)
		}
	}
}

func TestAttachRefuses(t *testing.T) {
	t.Parallel()
	b := newBroker(t, []credential.Binding{binding(credential.Static(secret))})
	const good = "https://api.example.com/"
	tests := []struct {
		name, url   string
		tenant, ref string
		change      func(*http.Request)
		want        error
	}{
		{name: "unknown reference", ref: "nope", want: credential.ErrUnknownRef},
		{name: "other tenant", tenant: "other", want: credential.ErrUnknownRef},
		{name: "no tenant", tenant: "-", want: credential.ErrUnknownRef},
		{name: "plain http", url: "http://api.example.com/", want: credential.ErrInsecure},
		{name: "loopback http without the option", url: "http://127.0.0.1/", want: credential.ErrInsecure},
		{name: "websocket scheme", url: "wss://api.example.com/", want: credential.ErrInsecure},
		{name: "other host", url: "https://evil.example.net/", want: credential.ErrHostNotBound},
		{name: "suffix of a host", url: "https://api.example.com.evil.net/", want: credential.ErrHostNotBound},
		{name: "prefix of a host", url: "https://xapi.example.com/", want: credential.ErrHostNotBound},
		{name: "wildcard apex", url: "https://files.example.com/", want: credential.ErrHostNotBound},
		{name: "wildcard two labels", url: "https://a.b.files.example.com/", want: credential.ErrHostNotBound},
		{name: "other IP", url: "https://192.0.2.8/", want: credential.ErrHostNotBound},
		{name: "user info that looks like a host", url: "https://api.example.com@evil.net/", want: credential.ErrHostNotBound},
		{name: "trailing dot", url: "https://api.example.com./", want: credential.ErrInvalidRequest},
		{name: "IPv6 zone", url: "https://[2001:db8::1%25eth0]/", want: credential.ErrInvalidRequest},
		{
			name: "non-ASCII letter that lowercases to ASCII", want: credential.ErrInvalidRequest,
			change: func(r *http.Request) { r.URL.Host, r.Host = "ap\xc4\xb0.example.com", "" },
		},
		{
			name: "Host field names another host", want: credential.ErrInvalidRequest,
			change: func(r *http.Request) { r.Host = "evil.example.net" },
		},
		{
			name: "Host field names another port", want: credential.ErrInvalidRequest,
			change: func(r *http.Request) { r.Host = "api.example.com:444" },
		},
		{
			name: "opaque URL", want: credential.ErrInvalidRequest,
			change: func(r *http.Request) { r.URL.Opaque = "//evil.example.net/" },
		},
		{
			name: "CONNECT", want: credential.ErrInvalidRequest,
			change: func(r *http.Request) { r.Method = http.MethodConnect },
		},
		{
			name: "bracketed name", want: credential.ErrInvalidRequest,
			change: func(r *http.Request) { r.URL.Host, r.Host = "[api.example.com]", "" },
		},
		{
			name: "empty port", want: credential.ErrInvalidRequest,
			change: func(r *http.Request) { r.URL.Host, r.Host = "api.example.com:", "" },
		},
		{
			name: "port out of range", want: credential.ErrInvalidRequest,
			change: func(r *http.Request) { r.URL.Host, r.Host = "api.example.com:70000", "" },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			target, tenant, ref := tt.url, tt.tenant, tt.ref
			if target == "" {
				target = good
			}
			switch tenant {
			case "":
				tenant = "acme"
			case "-":
				tenant = ""
			}
			if ref == "" {
				ref = "api"
			}
			req := newRequest(t, target)
			req.Header.Set("Authorization", "mine")
			if tt.change != nil {
				tt.change(req)
			}
			header, u := req.Header.Clone(), *req.URL
			done, err := b.Attach(t.Context(), tenant, ref, req)
			if !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
			if done != nil {
				t.Error("done is not nil")
			}
			if !reflect.DeepEqual(req.Header, header) || *req.URL != u {
				t.Errorf("request changed: %v %v", req.Header, req.URL)
			}
		})
	}
}

func TestAttachWithoutRequestOrBindings(t *testing.T) {
	t.Parallel()
	b := newBroker(t, []credential.Binding{binding(credential.Static(secret))})
	for _, req := range []*http.Request{nil, {}} {
		if _, err := b.Attach(t.Context(), "acme", "api", req); !errors.Is(err, credential.ErrInvalidRequest) {
			t.Errorf("request %v: %v", req != nil, err)
		}
	}
	var zero credential.Broker
	req := newRequest(t, "https://api.example.com/")
	if _, err := zero.Attach(t.Context(), "", "api", req); !errors.Is(err, credential.ErrUnknownRef) {
		t.Errorf("zero Broker: %v", err)
	}
}

func TestAttachRemovesClientCredentials(t *testing.T) {
	t.Parallel()
	bd := binding(credential.Static(secret))
	bd.Scheme = credential.Header("x-upstream-key")
	b := newBroker(t, []credential.Binding{bd}, credential.WithCredentialHeaders("x-other-key"))
	req := newRequest(t, "https://api.example.com/")
	req.URL.User = url.UserPassword("client", "client-password")
	for _, h := range []string{
		"Authorization", "Proxy-Authorization", "Cookie", "Api-Key", "X-Api-Key", "X-Auth-Token",
		"X-Goog-Api-Key", "Private-Token", "X-Other-Key", "X-Upstream-Key", "Host",
	} {
		req.Header.Set(h, "client")
	}
	// Spellings that only a hand-built map has.
	req.Header["x-upstream-key"] = []string{"client"}
	req.Header["authorization"] = []string{"client"}
	req.Header.Set("Accept", "text/plain")
	req.Trailer = http.Header{"Authorization": {"client"}, "X-Checksum": nil}
	if _, err := b.Attach(t.Context(), "acme", "api", req); err != nil {
		t.Fatal(err)
	}
	want := http.Header{"X-Upstream-Key": {secret}, "Accept": {"text/plain"}}
	if !reflect.DeepEqual(req.Header, want) {
		t.Errorf("header = %v", req.Header)
	}
	if _, ok := req.Trailer["Authorization"]; ok || len(req.Trailer) != 1 {
		t.Errorf("trailer = %v", req.Trailer)
	}
	if req.URL.User != nil {
		t.Error("URL user information kept")
	}
}

func TestSchemes(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name          string
		scheme        credential.Scheme
		secret, user  string
		header, value string
		fail          bool
	}{
		{name: "bearer", scheme: credential.Bearer, secret: "tok", header: "Authorization", value: "Bearer tok"},
		{
			name: "basic", scheme: credential.Basic, secret: "pw", user: "bob", header: "Authorization",
			value: "Basic " + base64.StdEncoding.EncodeToString([]byte("bob:pw")),
		},
		{
			name: "basic without username", scheme: credential.Basic, secret: "pw", header: "Authorization",
			value: "Basic " + base64.StdEncoding.EncodeToString([]byte(":pw")),
		},
		{name: "header", scheme: credential.Header("X-Key"), secret: "tok", header: "X-Key", value: "tok"},
		{name: "bearer empty", scheme: credential.Bearer, fail: true},
		{name: "bearer newline", scheme: credential.Bearer, secret: "a\r\nX: y", fail: true},
		{name: "basic empty", scheme: credential.Basic, fail: true},
		{name: "basic newline", scheme: credential.Basic, secret: "a\n", fail: true},
		{name: "basic colon in username", scheme: credential.Basic, secret: "pw", user: "a:b", fail: true},
		{name: "header empty name", scheme: credential.Header(""), secret: "tok", fail: true},
		{name: "header Host", scheme: credential.Header("host"), secret: "tok", fail: true},
		{name: "header bad name", scheme: credential.Header("a b"), secret: "tok", fail: true},
		{name: "header empty secret", scheme: credential.Header("X-Key"), fail: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			bd := binding(credential.Func(staticFunc(tt.secret, tt.user)))
			bd.Scheme = tt.scheme
			req := newRequest(t, "https://api.example.com/")
			_, err := newBroker(t, []credential.Binding{bd}).Attach(t.Context(), "acme", "api", req)
			if tt.fail {
				if !errors.Is(err, credential.ErrScheme) || len(req.Header) != 0 {
					t.Errorf("error = %v, header = %v", err, req.Header)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := req.Header.Get(tt.header); got != tt.value {
				t.Errorf("%s = %q, want %q", tt.header, got, tt.value)
			}
		})
	}
}

func TestCustomScheme(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		scheme func(*http.Request, credential.Material) error
		want   error
	}{
		{name: "signs the query", scheme: func(r *http.Request, _ credential.Material) error {
			r.URL.RawQuery = "sig=1"
			return nil
		}},
		{name: "fails halfway", want: credential.ErrScheme, scheme: func(r *http.Request, m credential.Material) error {
			r.Header.Set("X-Key", m.Secret.Reveal())
			r.URL.RawQuery = "key=" + m.Secret.Reveal()
			return errors.New("no")
		}},
		{name: "changes the host", want: credential.ErrInvalidRequest, scheme: func(r *http.Request, m credential.Material) error {
			r.Header.Set("X-Key", m.Secret.Reveal())
			r.URL.Host = "evil.example.net"
			return nil
		}},
		{name: "changes the Host field", want: credential.ErrInvalidRequest, scheme: func(r *http.Request, _ credential.Material) error {
			r.Host = "evil.example.net"
			return nil
		}},
		{name: "downgrades", want: credential.ErrInvalidRequest, scheme: func(r *http.Request, _ credential.Material) error {
			r.URL.Scheme = "http"
			return nil
		}},
		{name: "removes the URL", want: credential.ErrInvalidRequest, scheme: func(r *http.Request, _ credential.Material) error {
			r.URL = nil
			return nil
		}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			bd := binding(credential.Static(secret))
			bd.Scheme = tt.scheme
			req := newRequest(t, "https://api.example.com/p")
			_, err := newBroker(t, []credential.Binding{bd}).Attach(t.Context(), "acme", "api", req)
			if !errors.Is(err, tt.want) {
				t.Fatalf("error = %v, want %v", err, tt.want)
			}
			untouched := len(req.Header) == 0 && req.Host == "api.example.com" && req.Method == http.MethodGet &&
				req.URL.String() == "https://api.example.com/p"
			if tt.want != nil && !untouched {
				t.Errorf("request not restored: %v %v", req.Header, req.URL)
			}
		})
	}
}

func TestLoopbackHTTP(t *testing.T) {
	t.Parallel()
	bd := binding(credential.Static(secret))
	bd.Hosts = []string{"localhost", "127.0.0.1", "::1", "api.example.com"}
	b := newBroker(t, []credential.Binding{bd}, credential.WithLoopbackHTTP())
	for _, target := range []string{"http://localhost:8080/", "http://127.0.0.1/", "http://[::1]:80/"} {
		if _, err := b.Attach(t.Context(), "acme", "api", newRequest(t, target)); err != nil {
			t.Errorf("%s: %v", target, err)
		}
	}
	_, err := b.Attach(t.Context(), "acme", "api", newRequest(t, "http://api.example.com/"))
	if !errors.Is(err, credential.ErrInsecure) {
		t.Errorf("plain http to a name: %v", err)
	}
}

func TestHostPatterns(t *testing.T) {
	t.Parallel()
	accepted := []string{"example.com", "localhost", "*.example.com", "*.api.co.uk", "a_b.example", "::1", "10.0.0.1"}
	refused := []string{
		"", "*", "*.com", "*.localhost", "*.co.uk", "*.com.au", "*.*.example.com", "a*.example.com",
		"Example.com", "*.Example.com", "example.com.", "example.com:443", "https://example.com",
		"user:pass@example.com", "ex ample.com", "b\xc3\xbccher.example", "127.1", "0x7f.1", "2130706433",
		"::0001", "fe80::1%eth0", "*.10.0.0.1", "a..b",
	}
	build := func(host string, opts ...credential.Option) error {
		bd := binding(credential.Static(secret))
		bd.Hosts = []string{host}
		_, err := credential.New([]credential.Binding{bd}, opts...)
		return err
	}
	for _, h := range accepted {
		if err := build(h); err != nil {
			t.Errorf("%q: %v", h, err)
		}
	}
	for _, h := range refused {
		if err := build(h); !errors.Is(err, credential.ErrInvalidBinding) {
			t.Errorf("%q: error = %v", h, err)
		}
	}
	list := credential.WithPublicSuffix(func(d string) bool { return d == "pages.example" })
	if err := build("*.pages.example", list); !errors.Is(err, credential.ErrInvalidBinding) {
		t.Errorf("WithPublicSuffix: %v", err)
	}
	if err := build("*.example.com", list); err != nil {
		t.Errorf("WithPublicSuffix: %v", err)
	}
}

func TestNewErrors(t *testing.T) {
	t.Parallel()
	good := binding(credential.Static(secret))
	change := func(fn func(*credential.Binding)) []credential.Binding {
		bd := good
		fn(&bd)
		return []credential.Binding{bd}
	}
	for name, bindings := range map[string][]credential.Binding{
		"no reference": change(func(b *credential.Binding) { b.Ref = "" }),
		"no hosts":     change(func(b *credential.Binding) { b.Hosts = nil }),
		"no scheme":    change(func(b *credential.Binding) { b.Scheme = nil }),
		"no provider":  change(func(b *credential.Binding) { b.Provider = nil }),
		"duplicate":    {good, good},
	} {
		if _, err := credential.New(bindings); !errors.Is(err, credential.ErrInvalidBinding) {
			t.Errorf("%s: %v", name, err)
		}
	}
	for name, opt := range map[string]credential.Option{
		"timeout": credential.WithTimeout(0),
		"header":  credential.WithCredentialHeaders("a b"),
	} {
		if _, err := credential.New(nil, opt); !errors.Is(err, credential.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := credential.New(nil, nil); err != nil {
		t.Errorf("no bindings: %v", err)
	}
}

// Every Attach sees one whole set of bindings: the hosts of one never get the
// secret of another.
func TestReplaceWhileAttaching(t *testing.T) {
	t.Parallel()
	set := func(name string) []credential.Binding {
		bd := binding(credential.Static(name))
		bd.Hosts = []string{name + ".example.com"}
		return []credential.Binding{bd}
	}
	b := newBroker(t, set("a"))
	var wg sync.WaitGroup
	wg.Go(func() {
		for i := range 200 {
			if err := b.Replace(t.Context(), set([]string{"a", "b"}[i%2])); err != nil {
				t.Error(err)
			}
		}
	})
	for range 4 {
		wg.Go(func() {
			for range 200 {
				req := newRequest(t, "https://a.example.com/")
				_, err := b.Attach(t.Context(), "acme", "api", req)
				got := req.Header.Get("Authorization")
				if (err == nil && got != "Bearer a") || (err != nil && !errors.Is(err, credential.ErrHostNotBound)) {
					t.Errorf("got %q %v", got, err)
				}
			}
		})
	}
	wg.Wait()
}

func TestReplace(t *testing.T) {
	t.Parallel()
	bd := binding(credential.Static("old"))
	hosts := bd.Hosts
	b := newBroker(t, []credential.Binding{bd})
	hosts[0] = "evil.example.net" // New copied the hosts.
	if got, _, err := attach(t.Context(), t, b); err != nil || got != "Bearer old" {
		t.Fatalf("before: %q %v", got, err)
	}
	bad := binding(credential.Static("new"))
	bad.Hosts = []string{"*.com"}
	if err := b.Replace(t.Context(), []credential.Binding{bad}); !errors.Is(err, credential.ErrInvalidBinding) {
		t.Fatalf("Replace: %v", err)
	}
	if got, _, err := attach(t.Context(), t, b); err != nil || got != "Bearer old" {
		t.Fatalf("after a failed Replace: %q %v", got, err)
	}
	if err := b.Replace(t.Context(), []credential.Binding{binding(credential.Static("new"))}); err != nil {
		t.Fatal(err)
	}
	if got, _, err := attach(t.Context(), t, b); err != nil || got != "Bearer new" {
		t.Fatalf("after: %q %v", got, err)
	}
	if err := b.Replace(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if _, _, err := attach(t.Context(), t, b); !errors.Is(err, credential.ErrUnknownRef) {
		t.Errorf("after removing all: %v", err)
	}
}
