package gateway_test

import (
	"errors"
	"maps"
	"testing"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/gateway/core/gatewaytest"
)

var routes = []gateway.Route{
	{Host: "api.example.com", Method: "GET", Path: "/repos/{owner}/{repo}", Name: "repository.read"},
	{Host: "api.example.com", Path: "/repos/{owner}/{repo}/git/{rest...}", Name: "git"},
	{Host: "*.cdn.example.com", Port: 8443, Path: "/", Name: "cdn"},
	{Host: "[2001:db8::1]", Path: "/x/", Name: "six"},
}

func TestRouteClassifier(t *testing.T) {
	t.Parallel()
	c, err := gateway.NewRouteClassifier(routes[:3])
	if err != nil {
		t.Fatal(err)
	}
	op := func(host string, port uint16, method, path string) gateway.Operation {
		return gateway.Operation{Protocol: "http", Scheme: "https", Host: host, Port: port, Method: method, Path: path}
	}
	tests := []struct {
		name     string
		op       gateway.Operation
		want     string
		resource map[string]string
	}{
		{"match", op("api.example.com", 443, "GET", "/repos/a/b%40c"), "repository.read", map[string]string{"owner": "a", "repo": "b@c"}},
		{"other method", op("api.example.com", 443, "DELETE", "/repos/a/b"), "", nil},
		{"rest", op("api.example.com", 443, "POST", "/repos/a/b/git/refs/heads"), "git", map[string]string{"owner": "a", "repo": "b", "rest": "refs/heads"}},
		{"empty rest", op("api.example.com", 443, "POST", "/repos/a/b/git"), "git", map[string]string{"owner": "a", "repo": "b", "rest": ""}},
		{"too short", op("api.example.com", 443, "GET", "/repos/a"), "", nil},
		{"too long", op("api.example.com", 443, "GET", "/repos/a/b/c"), "", nil},
		{"trailing slash is another path", op("api.example.com", 443, "GET", "/repos/a/b/"), "", nil},
		{"empty segment", op("api.example.com", 443, "GET", "/repos/a/"), "", nil},
		{"other port", op("api.example.com", 444, "GET", "/repos/a/b"), "", nil},
		{"wildcard", op("x.cdn.example.com", 8443, "PUT", "/"), "cdn", nil},
		{"wildcard takes one label", op("y.x.cdn.example.com", 8443, "GET", "/"), "", nil},
		{"wildcard needs a label", op("cdn.example.com", 8443, "GET", "/"), "", nil},
		{"connect", gateway.Operation{Protocol: "connect", Host: "api.example.com", Port: 443}, "", nil},
		{"no scheme", gateway.Operation{Protocol: "http", Host: "api.example.com", Port: 443, Path: "/"}, "", nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			name, resource, ok := c.Classify(tt.op)
			if name != tt.want || ok != (tt.want != "") || !maps.Equal(resource, tt.resource) {
				t.Errorf("Classify = %q, %v, %v", name, resource, ok)
			}
		})
	}
}

func TestRouteClassifierConformance(t *testing.T) {
	t.Parallel()
	gatewaytest.Run(t, func(t *testing.T) gateway.Classifier {
		t.Helper()
		c, err := gateway.NewRouteClassifier(routes)
		if err != nil {
			t.Fatal(err)
		}
		return c
	})
}

func TestInvalidRoutes(t *testing.T) {
	t.Parallel()
	ok := gateway.Route{Host: "a.test", Path: "/", Name: "n"}
	for name, change := range map[string]func(*gateway.Route){
		"no host":          func(r *gateway.Route) { r.Host = "" },
		"upper case host":  func(r *gateway.Route) { r.Host = "A.test" },
		"host with port":   func(r *gateway.Route) { r.Host = "a.test:443" },
		"wildcard address": func(r *gateway.Route) { r.Host = "*.10.0.0.1" },
		"method":           func(r *gateway.Route) { r.Method = "get" },
		"no name":          func(r *gateway.Route) { r.Name = "" },
		"relative path":    func(r *gateway.Route) { r.Path = "a" },
		"dot segment":      func(r *gateway.Route) { r.Path = "/a/.." },
		"not normal":       func(r *gateway.Route) { r.Path = "/%61" },
		"empty segment":    func(r *gateway.Route) { r.Path = "/a//b" },
		"key twice":        func(r *gateway.Route) { r.Path = "/{a}/{a}" },
		"key twice, rest":  func(r *gateway.Route) { r.Path = "/{a}/{a...}" },
		"empty key":        func(r *gateway.Route) { r.Path = "/{}" },
		"rest not last":    func(r *gateway.Route) { r.Path = "/{a...}/b" },
		"query":            func(r *gateway.Route) { r.Path = "/a?b" },
	} {
		r := ok
		change(&r)
		if _, err := gateway.NewRouteClassifier([]gateway.Route{r}); !errors.Is(err, gateway.ErrInvalidOption) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// A route names requests, not what an upgrade or a connection would carry.
func TestRoutesDoNotNameWebSocket(t *testing.T) {
	t.Parallel()
	c, err := gateway.NewRouteClassifier([]gateway.Route{{Host: "a.test", Path: "/x", Name: "read"}})
	if err != nil {
		t.Fatal(err)
	}
	op := gateway.Operation{Protocol: gateway.ProtocolHTTP, Scheme: "https", Host: "a.test", Port: 443, Method: "GET", Path: "/x"}
	if _, _, ok := c.Classify(op); !ok {
		t.Fatal("the request is not named")
	}
	op.Protocol = gateway.ProtocolWebSocket
	if name, _, ok := c.Classify(op); ok {
		t.Errorf("the upgrade is named %q", name)
	}
}

func TestHostListRefusesWhatCannotMatch(t *testing.T) {
	t.Parallel()
	for _, e := range []string{"a.test", "A.test:443", "*.10.0.0.1:443", ":443", "a.test:0"} {
		if _, err := gateway.HostList(e); !errors.Is(err, gateway.ErrInvalidOption) {
			t.Errorf("%q: %v", e, err)
		}
	}
	match, err := gateway.HostList("*.a.test:22", "[::1]:443")
	if err != nil {
		t.Fatal(err)
	}
	if !match(gateway.Operation{Host: "git.a.test", Port: 22}) || !match(gateway.Operation{Host: "::1", Port: 443}) ||
		match(gateway.Operation{Host: "git.a.test", Port: 443}) || match(gateway.Operation{Host: "a.test", Port: 22}) {
		t.Error("wrong matches")
	}
}

func TestTLSModeString(t *testing.T) {
	t.Parallel()
	want := []string{"required", "selective", "passthrough", "disabled", "TLSMode(4)"}
	for i, w := range want {
		if got := gateway.TLSMode(i).String(); got != w {
			t.Errorf("%d: %s", i, got)
		}
	}
}
