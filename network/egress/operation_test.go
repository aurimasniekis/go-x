package egress_test

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"strings"
	"testing"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/network/egress"
)

// What the helpers build is what a gateway gives its Decider.
func TestOperationsAreThoseOfAGateway(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{
		"http://api.example.com/", "http://API.Example.COM./v1/items?page=2", "http://api.example.com:8080/a;b=1/c:d@e",
		"http://api.example.com", "http://192.0.2.1/x", "http://[2001:db8:0:0::1]/", "http://api.example.com/?a=%2F&b={}",
		"http://api_1.example.com/a/", "http://api.example.com/[x]!$&'()*+,=~",
	} {
		got, err := egress.RequestOperation(identity(), http.MethodGet, raw)
		if err != nil {
			t.Errorf("%s: %v", raw, err)
			continue
		}
		want, ok := seenByGateway(t, http.MethodGet, raw)
		if !ok {
			t.Errorf("%s: the gateway decided nothing", raw)
			continue
		}
		compareOperations(t, raw, got, want)
	}
}

func TestConnectOperation(t *testing.T) {
	t.Parallel()
	d := decider(t, compile(t, grant()))
	selective := decider(t, compile(t, grant()), egress.WithTLSMode(gateway.TLSSelective))
	excepted, err := gateway.HostList("pinned.example.com:443")
	if err != nil {
		t.Fatal(err)
	}
	for _, address := range []string{"API.example.com.:443", "pinned.example.com:443", "192.0.2.1:8443", "[2001:DB8:0::1]:443"} {
		got, err := d.ConnectOperation(identity(), address, excepted)
		if err != nil {
			t.Fatalf("%s: %v", address, err)
		}
		want, ok := connectSeenByGateway(t, address, excepted)
		if !ok {
			t.Fatalf("%s: the gateway decided nothing", address)
		}
		compareOperations(t, address, got, want)
		if op, err := selective.ConnectOperation(identity(), address, excepted); err != nil || op.WillInspect {
			t.Errorf("%s, selective: %+v, %v", address, op, err)
		}
		if op, err := d.ConnectOperation(identity(), address, nil); err != nil || !op.WillInspect {
			t.Errorf("%s, no exceptions: %+v, %v", address, op, err)
		}
		if _, err := d.Explain(t.Context(), got); err != nil {
			t.Errorf("Explain %s: %v", address, err)
		}
	}
}

func TestOperationsRefused(t *testing.T) {
	t.Parallel()
	d := decider(t, compile(t, grant()))
	for _, address := range []string{
		"", "api.example.com", "api.example.com:0", "api.example.com:080", "api.example.com:65536", "api.example.com:x",
		"*.example.com:443", "a b:443", "[192.0.2.1]:443", "[example.com]:443", "::1:443", "user@example.com:443",
		"[::ffff:192.0.2.1]:443", "127.1:443", "-a.example.com:443", "\xe2\x84\xaa.example.com:443",
	} {
		if op, err := d.ConnectOperation(identity(), address, nil); !errors.Is(err, egress.ErrUnsupported) {
			t.Errorf("%q: %+v, %v", address, op, err)
		}
	}
	const secret = "hunter2"
	for _, raw := range []string{
		"", "api.example.com/", "ftp://api.example.com/", "https:///a", "https://user:" + secret + "@api.example.com/",
		"https://api.example.com/a#" + secret, "https://api.example.com/a%20b", "https://api.example.com/a/../b",
		"https://api.example.com/./", "https://api.example.com/..;/", "https://api.example.com//a",
		"https://api.example.com/a b", "https://api.example.com/{x}", "https://api.example.com/?q=a b",
		"https://api.example.com:0/", "https://[::1/",
	} {
		_, err := egress.RequestOperation(identity(), http.MethodGet, raw)
		if !errors.Is(err, egress.ErrUnsupported) || strings.Contains(err.Error(), secret) {
			t.Errorf("%q: %v", raw, err)
		}
	}
	for _, method := range []string{"", "CONNECT", "connect", "GE T"} {
		if _, err := egress.RequestOperation(identity(), method, "https://api.example.com/"); !errors.Is(err, egress.ErrUnsupported) {
			t.Errorf("%q: %v", method, err)
		}
	}
	op, err := egress.RequestOperation(identity(), "GET", "https://api.example.com?x=1")
	if err != nil || op.Port != 443 || op.Path != "/" || op.Query != "x=1" {
		t.Errorf("%+v, %v", op, err)
	}
}

// Whatever RequestOperation accepts, a gateway reads the same way.
func FuzzRequestOperation(f *testing.F) {
	for _, s := range []string{"api.example.com/a?b", "A.example.com.:8080/%41", "[::1]/x;y", "a/..", "a@b/", "1.2.3.4.5/"} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, rest string) {
		raw := "http://" + rest
		got, err := egress.RequestOperation(identity(), http.MethodGet, raw)
		if err != nil {
			return
		}
		want, ok := seenByGateway(t, http.MethodGet, raw)
		if !ok {
			return // not a request net/http can carry, or an address the gateway refuses
		}
		compareOperations(t, raw, got, want)
	})
}

func compareOperations(t *testing.T, what string, got, want gateway.Operation) {
	t.Helper()
	got.Identity, want.Identity = gateway.Identity{}, gateway.Identity{}
	want.FlowID, want.BodyDigest, want.Resource = "", nil, nil
	if !reflect.DeepEqual(got, want) {
		t.Errorf("%q: %+v, the gateway %+v", what, got, want)
	}
}

// captured keeps the first operation a gateway asks about, and refuses it.
type captured struct {
	op    gateway.Operation
	asked bool
}

func (c *captured) Decide(_ context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
	c.op, c.asked = op, true
	return gateway.Verdict{}, nil
}

// seenByGateway returns what a gateway gives its Decider for a request of the
// explicit proxy, or false if it does not ask.
func seenByGateway(t *testing.T, method, raw string) (gateway.Operation, bool) {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		return gateway.Operation{}, false
	}
	return serveProxy(t, &http.Request{Method: method, URL: u, RequestURI: raw, Host: u.Host}, nil)
}

func connectSeenByGateway(t *testing.T, address string, excepted func(gateway.Operation) bool) (gateway.Operation, bool) {
	t.Helper()
	return serveProxy(t, &http.Request{Method: http.MethodConnect, URL: &url.URL{Host: address}, RequestURI: address, Host: address}, excepted)
}

func serveProxy(t *testing.T, r *http.Request, excepted func(gateway.Operation) bool) (gateway.Operation, bool) {
	t.Helper()
	var seen captured
	options := []gateway.Option{
		gateway.WithAuthenticator(gateway.AuthenticatorFunc(
			func(context.Context, *http.Request) (gateway.Identity, error) { return identity(), nil })), gateway.WithDecider(&seen), gateway.WithIPLiterals(),
	}
	if excepted != nil {
		options = append(options, gateway.WithTunnelExceptions(excepted))
	}
	g, err := gateway.New(options...)
	if err != nil {
		t.Fatal(err)
	}
	r.Proto, r.ProtoMajor, r.ProtoMinor, r.Header, r.Body = "HTTP/1.1", 1, 1, http.Header{}, http.NoBody
	g.ServeHTTP(httptest.NewRecorder(), r.WithContext(t.Context()))
	return seen.op, seen.asked
}
