//nolint:bodyclose // the helpers close the bodies they return
package gateway_test

import (
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/gateway/core/gatewaytest"
)

// credentials attaches "Bearer secret-<ref>" and records the calls.
type credentials struct {
	mu       sync.Mutex
	err      error
	attached []string
	statuses []int
}

func (c *credentials) Attach(_ context.Context, tenant, ref string, out *http.Request) (func(int), error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.attached = append(c.attached, tenant+" "+ref+" "+out.URL.Scheme+" "+out.URL.Hostname())
	if c.err != nil {
		return nil, c.err
	}
	out.Header.Set("Authorization", "Bearer secret-"+ref)
	return func(status int) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.statuses = append(c.statuses, status)
	}, nil
}

func (c *credentials) calls() (attached []string, statuses []int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.attached), slices.Clone(c.statuses)
}

func TestCredentials(t *testing.T) {
	t.Parallel()
	t.Run("attached", func(t *testing.T) {
		t.Parallel()
		creds := &credentials{}
		e := newEnv(t, gateway.WithCredentials(creds),
			gateway.WithDecider(gatewaytest.Allow(gateway.Verdict{Credential: "api", KeepClientCredentials: true})))
		resp, _ := do(t, e.client("alice"), http.MethodGet, e.server.URL("/x"), nil, http.Header{
			"Authorization": {"Bearer mine"}, "Cookie": {"a=b"},
		})
		r, _ := e.up.last(t)
		if resp.StatusCode != http.StatusOK || r.Header.Get("Authorization") != "Bearer secret-api" || r.Header.Get("Cookie") != "" {
			t.Errorf("status %d, upstream %v", resp.StatusCode, r.Header)
		}
		e.ended(gateway.ProtocolHTTP)
		attached, statuses := creds.calls()
		if !slices.Equal(attached, []string{"blue api https " + gatewaytest.Host}) || !slices.Equal(statuses, []int{200}) {
			t.Errorf("attached %v, done %v", attached, statuses)
		}
	})
	t.Run("no response", func(t *testing.T) {
		t.Parallel()
		creds := &credentials{}
		e := newEnv(t, gateway.WithCredentials(creds),
			gateway.WithDecider(gatewaytest.Allow(gateway.Verdict{Credential: "api"})))
		resp, body := get(t, e.client("alice"), "https://nowhere.test/x")
		wantRefusal(t, resp, body, 502, "upstream_error")
		e.ended(gateway.ProtocolHTTP)
		if _, statuses := creds.calls(); !slices.Equal(statuses, []int{0}) {
			t.Errorf("done %v", statuses)
		}
	})
	for name, opts := range map[string][]gateway.Option{
		"refused by the broker": {gateway.WithCredentials(&credentials{err: errors.New("wrong host")})},
		"no broker":             nil,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, append(opts, gateway.WithDecider(gatewaytest.Allow(gateway.Verdict{Credential: "api"})))...)
			resp, body := get(t, e.client("alice"), e.server.URL("/x"))
			wantRefusal(t, resp, body, 403, "credential_refused")
			if e.up.count() != 0 {
				t.Error("the upstream was reached")
			}
		})
	}
}

func TestTLSModes(t *testing.T) {
	t.Parallel()
	const (
		tunnel    = "tunnel"
		inspected = "inspected"
	)
	allow := gateway.Verdict{Allow: true}
	pass := gateway.Verdict{Allow: true, Passthrough: true}
	var (
		required    = gateway.TLSRequired
		selective   = gateway.TLSSelective
		passthrough = gateway.TLSPassthrough
		disabled    = gateway.TLSDisabled
	)
	tests := []struct {
		name     string
		mode     gateway.TLSMode
		excepted bool
		verdict  gateway.Verdict
		want     string // tunnel, inspected or a refusal code
		inspect  bool   // Operation.WillInspect of the CONNECT
	}{
		{"required", required, false, allow, inspected, true},
		{"required, passthrough without exception", required, false, pass, inspected, true},
		{"required, refused", required, false, gateway.Verdict{}, "denied", true},
		{"required, exception without passthrough", required, true, allow, inspected, false},
		{"required, both", required, true, pass, tunnel, false},
		{"required, refused exception", required, true, gateway.Verdict{}, "denied", false},
		{"selective", selective, false, allow, inspected, false},
		{"selective, passthrough", selective, false, pass, tunnel, false},
		{"selective, refused", selective, false, gateway.Verdict{Passthrough: true}, "denied", false},
		{"passthrough", passthrough, false, pass, tunnel, false},
		{"passthrough, allowed without Passthrough", passthrough, false, allow, "tunnel_refused", false},
		{"passthrough, refused", passthrough, false, gateway.Verdict{}, "denied", false},
		{"disabled", disabled, false, allow, "tunnel_refused", false},
		{"disabled, passthrough", disabled, false, pass, tunnel, false},
		{"tunnel with a credential", selective, false, gateway.Verdict{Allow: true, Passthrough: true, Credential: "c"}, "tunnel_unsupported", false},
		{"tunnel with a body limit", passthrough, false, gateway.Verdict{Allow: true, Passthrough: true, MaxBody: 10}, "tunnel_unsupported", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var excepted func(gateway.Operation) bool
			e := newEnv(t, gateway.WithTLSMode(tt.mode), gateway.WithCredentials(&credentials{}),
				gateway.WithTunnelExceptions(func(op gateway.Operation) bool { return excepted(op) }))
			list, err := gateway.HostList(e.server.TLSAddr())
			if err != nil {
				t.Fatal(err)
			}
			excepted = func(op gateway.Operation) bool { return tt.excepted && list(op) }
			e.decider.Set(func(_ context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
				if op.Protocol == gateway.ProtocolConnect {
					return tt.verdict, nil
				}
				return gateway.Verdict{Allow: true}, nil
			})

			// Which CA the client trusts tells a tunnel from inspection.
			switch tt.want {
			case tunnel:
				if resp, body := get(t, e.tunnelClient("alice"), e.server.URL("/x")); resp.StatusCode != http.StatusOK || body != "ok" {
					t.Errorf("got %d %q", resp.StatusCode, body)
				}
			case inspected:
				if resp, body := get(t, e.client("alice"), e.server.URL("/x")); resp.StatusCode != http.StatusOK || body != "ok" {
					t.Errorf("got %d %q", resp.StatusCode, body)
				}
			default:
				_, reply := e.connect("alice", e.server.TLSAddr())
				body, _ := io.ReadAll(reply.Body)
				wantRefusal(t, reply, string(body), 403, tt.want)
				if e.up.count() != 0 {
					t.Error("the upstream was reached")
				}
			}
			calls := e.decider.Calls()
			if len(calls) == 0 {
				t.Fatal("nothing was decided")
			}
			op := calls[0].Operation
			if op.Protocol != gateway.ProtocolConnect || op.WillInspect != tt.inspect || op.Entry != gateway.EntryProxy ||
				op.Method != "" || op.Path != "" || op.Scheme != "" || op.Inspected || op.BodyDigest != nil {
				t.Errorf("CONNECT operation: %+v", op)
			}
		})
	}
}

// broken fails in the ways inspection can fail before the handshake.
type broken struct{ err error }

func (b broken) Certificate(context.Context, string, string) (*tls.Certificate, error) {
	return nil, b.err
}

func TestFailedInspectionNeverBecomesATunnel(t *testing.T) {
	t.Parallel()
	for name, certificates := range map[string]gateway.Certificates{
		"no certificates": nil,
		"error":           broken{errors.New("key store down")},
		"no certificate":  broken{},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, gateway.WithCertificates(certificates), gateway.WithTLSMode(gateway.TLSSelective))
			_, reply := e.connect("alice", e.server.TLSAddr())
			body, _ := io.ReadAll(reply.Body)
			wantRefusal(t, reply, string(body), 403, "inspection_unavailable")
		})
	}
	t.Run("client rejects the certificate", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		// A client that pins the real server cannot get through.
		if code, err := status(t.Context(), e.tunnelClient("alice"), e.server.URL("/x")); err == nil {
			t.Fatalf("the request went through: %d", code)
		}
		if e.up.count() != 0 {
			t.Error("the upstream was reached")
		}
	})
	t.Run("not TLS", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		conn, reply := e.connect("alice", e.server.Addr())
		if reply.StatusCode != http.StatusOK {
			t.Fatal(reply.Status)
		}
		_, _ = io.WriteString(conn, "GET /x HTTP/1.1\r\nHost: x\r\n\r\n")
		_, _ = io.ReadAll(conn)
		if e.up.count() != 0 {
			t.Error("the upstream was reached")
		}
	})
}

func TestInspectedHTTP1(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	addr := e.server.TLSAddr()
	conn, _ := e.connect("alice", addr)
	tc := tlsClient(t, conn, gatewaytest.Host)
	for range 3 {
		if resp, body := send(t, tc, "GET /x HTTP/1.1\r\nHost: "+addr+"\r\n\r\n"); resp.StatusCode != http.StatusOK || body != "ok" {
			t.Fatalf("got %d %q", resp.StatusCode, body)
		}
	}
	resp, body := send(t, tc, "CONNECT "+addr+" HTTP/1.1\r\nHost: "+addr+"\r\n\r\n")
	if resp.StatusCode == http.StatusOK {
		t.Errorf("CONNECT inside a connection: %d %q", resp.StatusCode, body)
	}
}

func TestIdleTunnelIsClosed(t *testing.T) {
	t.Parallel()
	clk := newTestClock()
	e := newEnv(t, gateway.WithClock(clk), gateway.WithTLSMode(gateway.TLSPassthrough), gateway.WithIdleTimeout(3*time.Minute),
		// The clock jumps here, which would time out a re-decision under way.
		gateway.WithRevalidate(24*time.Hour),
		gateway.WithDecider(gatewaytest.Allow(gateway.Verdict{Passthrough: true})))
	conn, reply := e.connect("alice", e.server.Addr())
	if reply.StatusCode != http.StatusOK {
		t.Fatal(reply.Status)
	}
	clk.await(t, 3*time.Minute)
	clk.Advance(2 * time.Minute)
	// Traffic moves the deadline.
	resp, _ := send(t, conn, "GET /x HTTP/1.1\r\nHost: x\r\n\r\n")
	if resp.StatusCode != http.StatusOK {
		t.Fatal(resp.Status)
	}
	clk.Advance(time.Minute)
	clk.await(t, 2*time.Minute)
	clk.Advance(2 * time.Minute)
	if _, err := io.ReadAll(conn); err != nil {
		var ne net.Error
		if errors.As(err, &ne) && ne.Timeout() {
			t.Fatal("the tunnel stayed open")
		}
	}
	if s := e.ended(gateway.ProtocolConnect); s.Code != "idle" || s.Sent == 0 || s.Received == 0 {
		t.Errorf("summary %+v", s)
	}
}

// sink fails while broken, and keeps what it accepted.
type sink struct {
	mu     sync.Mutex
	broken bool
	audit.MemorySink
}

func (s *sink) Write(ctx context.Context, e audit.Event) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.broken {
		return errors.New("disk full")
	}
	return s.MemorySink.Write(ctx, e)
}

func TestAudit(t *testing.T) {
	t.Parallel()
	e := newEnv(t, gateway.WithCredentials(&credentials{}))
	e.decider.Set(func(_ context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
		return gateway.Verdict{Allow: op.Path != "/no", Credential: "api", Revision: "r1", Reason: "rule 2"}, nil
	})
	c := e.client("alice")
	do(t, c, http.MethodGet, e.server.URL("/yes?token=hidden"), nil, nil)
	e.ended(gateway.ProtocolHTTP)
	get(t, c, e.server.URL("/no"))
	e.ended(gateway.ProtocolHTTP)
	// An unknown client is not recorded.
	get(t, e.client("mallory"), e.server.PlainURL("/x"))

	var events []audit.Event
	for _, ev := range e.audit.Events() {
		if ev.Details["protocol"] == gateway.ProtocolHTTP { // not the connection's
			events = append(events, ev)
		}
	}
	var got []string
	for _, ev := range events {
		got = append(got, ev.Action+" "+string(ev.Outcome)+" "+ev.Reason)
		if ev.Actor.ID != "alice" || ev.Details["tenant"] != "blue" || !strings.HasPrefix(ev.Target.ID, gatewaytest.Host+":") {
			t.Errorf("event %+v", ev)
		}
		for k, v := range ev.Details {
			if s, ok := v.(string); ok && (strings.Contains(s, "hidden") || strings.Contains(s, "secret-")) {
				t.Errorf("detail %s holds %q", k, s)
			}
		}
	}
	want := []string{"gateway.allow success rule 2", "gateway.end success ", "gateway.deny denied denied"}
	if !slices.Equal(got, want) {
		t.Errorf("events %q, want %q", got, want)
	}
	if d := events[0].Details; d["method"] != "GET" || d["path"] != "/yes" || d["credential"] != "api" || d["revision"] != "r1" {
		t.Errorf("details %v", d)
	}
}

func TestLostAuditRecords(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		verdict gateway.Verdict
		status  int
	}{
		{"ordinary request goes on", gateway.Verdict{}, 200},
		{"credential is not used", gateway.Verdict{Credential: "api"}, 503},
		{"required record", gateway.Verdict{AuditRequired: true}, 503},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			creds := &credentials{}
			e := newEnv(t, gateway.WithCredentials(creds), gateway.WithAudit(audit.New(&sink{broken: true})),
				gateway.WithDecider(gatewaytest.NewDecider(
					func(_ context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
						v := tt.verdict
						v.Allow = true
						// A connection that requires its record is the next case.
						v.AuditRequired = v.AuditRequired && op.Protocol == gateway.ProtocolHTTP
						return v, nil
					})))
			resp, body := get(t, e.client("alice"), e.server.URL("/x"))
			e.ended(gateway.ProtocolHTTP)
			if resp.StatusCode != tt.status {
				t.Fatalf("got %d %q", resp.StatusCode, body)
			}
			if tt.status != 200 {
				if refusalCode(body) != "audit_unavailable" || e.up.count() != 0 {
					t.Errorf("body %q, %d requests upstream", body, e.up.count())
				}
				if attached, _ := creds.calls(); len(attached) != 0 {
					t.Errorf("attached %v", attached)
				}
			}
			if e.gateway.Stats().AuditLost == 0 {
				t.Error("no loss counted")
			}
		})
	}
	t.Run("connections", func(t *testing.T) {
		t.Parallel()
		for _, mode := range []gateway.TLSMode{gateway.TLSSelective, gateway.TLSPassthrough} {
			e := newEnv(t, gateway.WithTLSMode(mode), gateway.WithAudit(audit.New(&sink{broken: true})),
				gateway.WithDecider(gatewaytest.Allow(gateway.Verdict{AuditRequired: true, Passthrough: true})))
			_, reply := e.connect("alice", e.server.TLSAddr())
			body, _ := io.ReadAll(reply.Body)
			wantRefusal(t, reply, string(body), 503, "audit_unavailable")
		}
	})
}

func TestInspectedConnectionsAreObserved(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	c := e.client("alice")
	get(t, c, e.server.URL("/x"))
	c.CloseIdleConnections()
	if s := e.ended(gateway.ProtocolConnect); s.Status != http.StatusOK || s.Code != "" || s.Operation.Host != gatewaytest.Host {
		t.Errorf("summary %+v", s)
	}
}

func TestRefusalDetails(t *testing.T) {
	t.Parallel()
	e := newEnv(t, gateway.WithDecider(gatewaytest.NewDecider(func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
		return gateway.Verdict{Code: "approval_required", Reason: "ask", Details: map[string]string{"approval_id": "apr_1"}}, nil
	})))
	resp, body := get(t, e.client("alice"), e.server.PlainURL("/x"))
	const want = `{"code":"approval_required","message":"ask","details":{"approval_id":"apr_1"}}`
	if resp.StatusCode != http.StatusForbidden || strings.TrimSpace(body) != want {
		t.Errorf("got %d %s", resp.StatusCode, body)
	}
}

func TestResponsePassesThrough(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.up.respond = func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Alt-Svc", `h3=":443"`)
		w.Header().Set("Location", "https://elsewhere.test/")
		w.Header().Set("Trailer", "X-Sum")
		w.Header().Set("Set-Cookie", "a=b")
		w.WriteHeader(http.StatusFound)
		_, _ = io.WriteString(w, "moved")
		w.Header().Set("X-Sum", "42")
	}
	for _, url := range []string{e.server.PlainURL("/x"), e.server.URL("/x")} {
		resp, body := get(t, e.client("alice"), url)
		// A redirect is the client's to follow, and to be decided.
		if resp.StatusCode != http.StatusFound || body != "moved" || resp.Header.Get("Set-Cookie") != "a=b" ||
			resp.Header.Get("Alt-Svc") != "" || resp.Trailer.Get("X-Sum") != "42" {
			t.Errorf("got %d %q %v %v", resp.StatusCode, body, resp.Header, resp.Trailer)
		}
	}
}

func TestBrokenUpstreamResponse(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.up.respond = func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, "part")
		_ = http.NewResponseController(w).Flush()
		panic(http.ErrAbortHandler)
	}
	for _, url := range []string{e.server.PlainURL("/x"), e.server.URL("/x")} {
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := e.client("alice").Do(req)
		if err != nil {
			t.Fatal(err)
		}
		if body, err := io.ReadAll(resp.Body); err == nil {
			t.Errorf("%s: the cut response read as complete: %q", url, body)
		}
		_ = resp.Body.Close()
		if s := e.ended(gateway.ProtocolHTTP); s.Code != "upstream_error" {
			t.Errorf("summary %+v", s)
		}
	}
}
