package credential_test

import (
	"errors"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	credential "github.com/aurimasniekis/go-x/credential/core"
)

// FuzzAttachDestination checks the host binding against what net/url makes of
// the request that would be sent.
func FuzzAttachDestination(f *testing.F) {
	for _, seed := range []string{
		"api.example.com", "API.example.com:443", "evil.net", "api.example.com@evil.net", "[::1]:80",
		"x.files.example.com", "api.example.com.", "ap\xc4\xb0.example.com", "api.example.com%2f.evil.net",
	} {
		f.Add(seed, "")
		f.Add("api.example.com", seed)
	}
	b, err := credential.New([]credential.Binding{binding(credential.Static(secret))})
	if err != nil {
		f.Fatal(err)
	}
	bound := func(host string) bool {
		host = strings.ToLower(host)
		label, rest, _ := strings.Cut(host, ".")
		return host == "api.example.com" || host == "192.0.2.7" || host == "2001:db8::1" ||
			label != "" && rest == "files.example.com"
	}
	f.Fuzz(func(t *testing.T, urlHost, hostField string) {
		req := &http.Request{
			Method: http.MethodGet, Host: hostField, Header: http.Header{},
			URL: &url.URL{Scheme: "https", Host: urlHost, Path: "/"},
		}
		if _, err := b.Attach(t.Context(), "acme", "api", req); err != nil {
			if req.Header.Get("Authorization") != "" {
				t.Fatal("refused, but the header is set")
			}
			return
		}
		again, err := url.Parse(req.URL.String())
		if err != nil || !bound(again.Hostname()) {
			t.Fatalf("attached for %q (%v)", req.URL.Host, err)
		}
		if hostField != "" && !bound((&url.URL{Host: hostField}).Hostname()) {
			t.Fatalf("attached with Host %q", hostField)
		}
	})
}

// FuzzPool answers a pool's requests with any statuses at any times and
// checks that no member serves while it cools down.
func FuzzPool(f *testing.F) {
	f.Add(uint8(0), []byte{1, 0, 2, 0, 0, 7, 1, 200})
	f.Add(uint8(2), []byte{2, 0, 2, 0, 2, 0, 2, 255})
	f.Fuzz(func(t *testing.T, strategy uint8, steps []byte) {
		clock := newClock()
		p := newPool(t, members("a", "b", "c"), credential.WithStrategy(credential.Strategy(strategy%3)))
		b := newBroker(t, []credential.Binding{pooled(p)}, credential.WithClock(clock.Now))
		statuses := []int{200, 401, 429, 500}
		for i := 0; i+1 < len(steps); i += 2 {
			clock.Add(time.Duration(steps[i+1]) * time.Second)
			before := p.Stats()
			header, done, err := attach(t.Context(), t, b)
			resting := 0
			for _, s := range before {
				if s.CoolingUntil.After(clock.Now()) {
					resting++
					if strings.HasSuffix(header, "-"+s.Name) {
						t.Fatalf("%s served while cooling", s.Name)
					}
				}
			}
			if err != nil {
				if !errors.Is(err, credential.ErrPoolExhausted) || resting != len(before) || header != "" {
					t.Fatalf("refused with %d of %d resting: %v", resting, len(before), err)
				}
				continue
			}
			done(statuses[int(steps[i])%len(statuses)])
		}
	})
}

// FuzzHostPattern checks that no accepted pattern matches a host outside it.
func FuzzHostPattern(f *testing.F) {
	for _, seed := range []string{"example.com", "*.example.com", "*.com", "*.co.uk", "::1", "127.1", "a_b.c"} {
		f.Add(seed, "api.example.com")
	}
	f.Fuzz(func(t *testing.T, pattern, host string) {
		bd := binding(credential.Static(secret))
		bd.Hosts = []string{pattern}
		b, err := credential.New([]credential.Binding{bd})
		if err != nil {
			return
		}
		req := &http.Request{
			Method: http.MethodGet, Header: http.Header{},
			URL: &url.URL{Scheme: "https", Host: host},
		}
		if _, err := b.Attach(t.Context(), "acme", "api", req); err != nil {
			return
		}
		got := strings.ToLower(req.URL.Hostname())
		if base, wild := strings.CutPrefix(pattern, "*."); wild {
			label, rest, _ := strings.Cut(got, ".")
			if label == "" || rest != base || !strings.Contains(base, ".") {
				t.Fatalf("%q matched %q", pattern, got)
			}
		} else if got != pattern {
			t.Fatalf("%q matched %q", pattern, got)
		}
	})
}
