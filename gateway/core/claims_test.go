//nolint:bodyclose // the helpers close the bodies they return
package gateway_test

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"testing"
	"time"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/gateway/core/gatewaytest"
)

// A sweep asks about at most 16 flows at once, and cuts only what is refused:
// other requests on the same inspected connection go on.
func TestSweepIsBoundedAndCutsOneStream(t *testing.T) {
	t.Parallel()
	const flows = 20
	e := newEnv(t)
	c := e.client("alice")
	var streams []io.Reader
	for range flows {
		streams = append(streams, openStream(t, c, e.server.URL("/stream")))
	}

	var (
		mu            sync.Mutex
		running, most int
		cut           string
		total         int
	)
	release := make(chan struct{})
	full := make(chan struct{})
	e.decider.Set(func(_ context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
		mu.Lock()
		running++
		total++
		if running > most {
			most = running
			if most == 16 {
				close(full)
			}
		}
		refuse := op.Protocol == gateway.ProtocolHTTP && (cut == "" || cut == op.FlowID)
		if refuse {
			cut = op.FlowID
		}
		mu.Unlock()
		<-release
		mu.Lock()
		running--
		mu.Unlock()
		return gateway.Verdict{Allow: !refuse}, nil
	})
	e.gateway.Invalidate()
	<-full
	close(release)
	if s := e.ended(gateway.ProtocolHTTP); s.Code != "revoked" || s.Operation.FlowID != cut {
		t.Fatalf("summary %+v", s)
	}
	close(e.up.release)
	whole := 0
	for _, s := range streams {
		if rest, err := io.ReadAll(s); err == nil && string(rest) == "last\n" {
			whole++
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if most != 16 || whole != flows-1 {
		t.Errorf("at most %d at once, %d of %d streams whole", most, whole, flows)
	}
}

func TestIdleAndShutdownCloseInspectedConnections(t *testing.T) {
	t.Parallel()
	t.Run("idle", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, gateway.WithIdleTimeout(200*time.Millisecond))
		get(t, e.client("alice"), e.server.URL("/x"))
		if s := e.ended(gateway.ProtocolConnect); s.Code != "" {
			t.Errorf("summary %+v", s)
		}
	})
	t.Run("shutdown", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		get(t, e.client("alice"), e.server.URL("/x"))
		ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
		defer cancel()
		if err := e.gateway.Shutdown(ctx); err != nil {
			t.Fatal(err)
		}
	})
}

func TestNamesAreResolvedFullyQualified(t *testing.T) {
	t.Parallel()
	asked := make(chan string, 1)
	e := newEnv(t, gateway.WithResolver(resolverFunc(func(host string) { asked <- host })))
	get(t, e.client("alice"), "http://db/x")
	if got := <-asked; got != "db." {
		t.Errorf("looked up %q", got)
	}
}

type resolverFunc func(host string)

func (f resolverFunc) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	f(host)
	return gatewaytest.Resolver{}.LookupNetIP(ctx, network, host)
}

func TestRequestTrailersAreDropped(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, e.server.URL("/x"), io.MultiReader(strings.NewReader("body")))
	if err != nil {
		t.Fatal(err)
	}
	req.Trailer = http.Header{"X-Late": {"v"}}
	resp, err := e.client("alice").Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if r, body := e.up.last(t); body != "body" || len(r.Trailer) != 0 || r.Header.Get("Trailer") != "" {
		t.Errorf("upstream got %q, trailers %v", body, r.Trailer)
	}
}

func TestLargeHeadersInsideAConnection(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	conn, _ := e.connect("alice", e.server.TLSAddr()) //nolint:bodyclose // the connection follows the reply
	tc := tlsClient(t, conn, gatewaytest.Host)
	resp, _ := send(t, tc, "GET /x HTTP/1.1\r\nHost: "+e.server.TLSAddr()+"\r\nX-Big: "+strings.Repeat("a", 80<<10)+"\r\n\r\n")
	if resp.StatusCode != http.StatusRequestHeaderFieldsTooLarge || e.up.count() != 0 {
		t.Errorf("status %d", resp.StatusCode)
	}
}

func TestConnectOverHTTP2IsRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	r := httptest.NewRequestWithContext(t.Context(), http.MethodConnect, "example.com:443", nil)
	r.Proto, r.ProtoMajor, r.ProtoMinor = "HTTP/2.0", 2, 0
	r.SetBasicAuth("alice", "alice")
	r.Header.Set("Proxy-Authorization", r.Header.Get("Authorization"))
	w := httptest.NewRecorder()
	e.gateway.ServeHTTP(w, r)
	if w.Code != http.StatusHTTPVersionNotSupported || refusalCode(w.Body.String()) != "connect_needs_http1" {
		t.Errorf("got %d %s", w.Code, w.Body)
	}
}
