package dist_test

import (
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/claude/dist"
	"github.com/aurimasniekis/go-x/claude/dist/disttest"
	"github.com/aurimasniekis/go-x/clock"
)

func TestVersions(t *testing.T) {
	t.Parallel()
	valid := map[string]bool{
		"2.1.322": true, "0.0.0": true, "10.20.30": true, "": false, "2.1": false, "2.1.3.4": false, "v2.1.3": false,
		"02.1.3": false, "2.1.3-rc1": false, "2.1.x": false, "1234567.0.0": false,
	}
	for v, want := range valid {
		t.Run("valid/"+v, func(t *testing.T) {
			t.Parallel()
			if got := dist.ValidVersion(v); got != want {
				t.Fatalf("ValidVersion(%q) = %v, want %v", v, got, want)
			}
		})
	}
	cmp := []struct {
		name string
		a, b dist.Version
		want int
	}{
		{"equal", "1.2.3", "1.2.3", 0},
		{"patch", "1.2.3", "1.2.4", -1},
		{"minor beats patch", "1.3.0", "1.2.9", 1},
		{"numeric not lexical", "1.10.0", "1.9.0", 1},
		{"major", "2.0.0", "10.0.0", -1},
	}
	for _, c := range cmp {
		t.Run("compare/"+c.name, func(t *testing.T) {
			t.Parallel()
			if got := dist.CompareVersions(c.a, c.b); got != c.want {
				t.Fatalf("CompareVersions(%s, %s) = %d, want %d", c.a, c.b, got, c.want)
			}
		})
	}
	if !dist.ValidChannel("latest") || !dist.ValidChannel("stable") || dist.ValidChannel("beta") {
		t.Fatal("ValidChannel wrong")
	}
	if !dist.ValidTarget("stable") || !dist.ValidTarget("1.2.3") || dist.ValidTarget("nope") {
		t.Fatal("ValidTarget wrong")
	}
	if dist.Version("1.2.3").String() != "1.2.3" {
		t.Fatal("String")
	}
}

func TestPlatform(t *testing.T) {
	t.Parallel()
	p, err := dist.Platform()
	if err != nil {
		t.Skipf("unsupported platform: %v", err)
	}
	if p == "" {
		t.Fatal("empty platform")
	}
}

func TestNewRejectsBadOptions(t *testing.T) {
	t.Parallel()
	good := t.TempDir()
	tests := []struct {
		name string
		dir  string
		opts []dist.Option
	}{
		{"relative dir", "cache", nil},
		{"http base", good, []dist.Option{dist.WithBaseURL("http://example.com/x")}},
		{"base with credentials", good, []dist.Option{dist.WithBaseURL("https://u:p@example.com/x")}},
		{"base with query", good, []dist.Option{dist.WithBaseURL("https://example.com/x?a=b")}},
		{"base without host", good, []dist.Option{dist.WithBaseURL("not a url")}},
		{"unknown platform", good, []dist.Option{dist.WithPlatform("plan9-mips")}},
		{"negative keep", good, []dist.Option{dist.WithKeep(-1)}},
		{"zero refresh", good, []dist.Option{dist.WithRefresh(0)}},
		{"zero timeout", good, []dist.Option{dist.WithDownloadTimeout(0)}},
		{"nil clock", good, []dist.Option{dist.WithClock(nil)}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := dist.New(tc.dir, append([]dist.Option{dist.WithPlatform(disttest.Platform)}, tc.opts...)...)
			if !errors.Is(err, dist.ErrInvalidOption) {
				t.Fatalf("err = %v, want ErrInvalidOption", err)
			}
		})
	}
}

func TestNewDefaults(t *testing.T) {
	t.Parallel()
	m, err := dist.New(t.TempDir(), dist.WithPlatform("darwin-arm64"), dist.WithClock(clock.System()),
		dist.WithKeep(2), dist.WithRefresh(1), dist.WithDownloadTimeout(1), dist.WithLogger(nil))
	if err != nil {
		t.Fatal(err)
	}
	defer m.Close()
	if m.Platform() != "darwin-arm64" || m.Dir() == "" {
		t.Fatalf("Platform %q Dir %q", m.Platform(), m.Dir())
	}
}

func TestRedirectPolicy(t *testing.T) {
	t.Parallel()
	check := dist.CheckRedirect("https://host.example/base")
	tests := []struct {
		name    string
		target  string
		via     int
		wantErr bool
	}{
		{"same host", "https://host.example/other", 1, false},
		{"same host different case", "https://HOST.example/other", 1, false},
		{"downgrade to http", "http://host.example/other", 1, true},
		{"other host", "https://evil.example/other", 1, true},
		{"too many", "https://host.example/other", 5, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if err := check(tc.target, tc.via); (err != nil) != tc.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestResolve(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.add("2.1.1", "2.1.2")
	e.srv.SetPointer("latest", "2.1.2")
	e.srv.SetPointer("stable", "2.1.1")
	e.srv.SetPointer("garbage", "x")

	tests := []struct {
		target  string
		want    dist.Version
		wantErr error
	}{
		{"", "2.1.2", nil},
		{"latest", "2.1.2", nil},
		{"stable", "2.1.1", nil},
		{"9.9.9", "9.9.9", nil}, // validated only
		{"beta", "", dist.ErrInvalidVersion},
		{"v1.2.3", "", dist.ErrInvalidVersion},
	}
	for _, tc := range tests {
		t.Run(tc.target, func(t *testing.T) {
			t.Parallel()
			got, err := e.m.Resolve(ctxT(t), tc.target)
			if !errors.Is(err, tc.wantErr) || got != tc.want {
				t.Fatalf("Resolve(%q) = %q, %v; want %q, %v", tc.target, got, err, tc.want, tc.wantErr)
			}
		})
	}
}

func TestResolveMemoisesUntilRefresh(t *testing.T) {
	t.Parallel()
	e := newEnv(t, dist.WithRefresh(time.Minute))
	e.srv.SetPointer("latest", "2.1.1")
	resolve := func() dist.Version {
		t.Helper()
		v, err := e.m.Resolve(ctxT(t), "latest")
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	if resolve() != "2.1.1" {
		t.Fatal("first")
	}
	e.srv.SetPointer("latest", "2.1.2")
	if resolve() != "2.1.1" {
		t.Fatal("pointer was not memoised")
	}
	e.clk.Advance(time.Minute)
	if resolve() != "2.1.2" {
		t.Fatal("pointer was not refreshed after the interval")
	}
	// A new manager on the same directory starts from the persisted pointer: it is fresh for its clock.
	e.srv.SetPointer("latest", "2.1.3")
	m2 := e.srv.Manager(t, e.dir, dist.WithClock(e.clk), dist.WithRefresh(time.Minute))
	if v, err := m2.Resolve(ctxT(t), "latest"); err != nil || v != "2.1.2" {
		t.Fatalf("persisted pointer = %q, %v", v, err)
	}
}

func TestResolveBadPointer(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		pointer string
		set     bool
		wantErr error
	}{
		{"not a version", "latest-ish", true, dist.ErrInvalidVersion},
		{"too long", string(make([]byte, 200)), true, nil},
		{"missing", "", false, dist.ErrNotFound},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			if tc.set {
				e.srv.SetPointer("latest", tc.pointer)
			}
			_, err := e.m.Resolve(ctxT(t), "latest")
			if err == nil || (tc.wantErr != nil && !errors.Is(err, tc.wantErr)) {
				t.Fatalf("err = %v, want %v", err, tc.wantErr)
			}
		})
	}
}

func TestHTTPStatusIsAnError(t *testing.T) {
	t.Parallel()
	srv := disttest.New(t)
	m := srv.Manager(t, t.TempDir(), dist.WithHTTPClient(&http.Client{Transport: failingTransport{}}))
	if _, err := m.Resolve(ctxT(t), "latest"); err == nil {
		t.Fatal("want a transport error")
	}
}

type failingTransport struct{}

func (failingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("offline")
}
