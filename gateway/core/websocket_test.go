//nolint:bodyclose // the helpers close the bodies they return
package gateway_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
)

// switching is an upstream that upgrades, greets in the same write as its 101
// and then echoes.
func switching(protocol string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		conn, rw, err := http.NewResponseController(w).Hijack()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		_, _ = rw.WriteString("HTTP/1.1 101 Switching Protocols\r\nConnection: Upgrade\r\nUpgrade: " + protocol +
			"\r\nAlt-Svc: h3=\":443\"\r\nX-Seen: " + r.Header.Get("Upgrade") + "\r\n\r\nhello\n")
		if rw.Flush() != nil {
			return
		}
		_, _ = io.Copy(conn, rw.Reader)
	}
}

// socket is an open WebSocket through the gateway.
type socket struct {
	conn net.Conn
	r    *bufio.Reader
	resp *http.Response
}

var socketEntries = []string{"proxy", "proxy inspected", "transparent tls", "transparent http"}

// dialSocket sends an upgrade request with "early" right behind it, in one
// write.
func (e *env) dialSocket(entry, extra string) socket {
	t := e.t
	t.Helper()
	var (
		conn        net.Conn
		requestLine = "GET /ws"
		host        string
	)
	switch entry {
	case "proxy":
		var err error
		conn, err = new(net.Dialer).DialContext(t.Context(), "tcp", e.proxy.Addr())
		if err != nil {
			t.Fatal(err)
		}
		host = e.server.Addr()
		requestLine = "GET http://" + host + "/ws"
		extra += "Proxy-Authorization: Basic YWxpY2U6YWxpY2U=\r\n"
	case "proxy inspected":
		host = e.server.TLSAddr()
		raw, reply := e.connect("alice", host)
		if reply.StatusCode != http.StatusOK {
			t.Fatalf("CONNECT: %d", reply.StatusCode)
		}
		conn = tlsClient(t, raw, strings.Split(host, ":")[0])
	case "transparent tls":
		host = e.server.TLSAddr()
		port := portOf(t, host)
		s := serve(t, e.gateway, port, on(port, gateway.ServiceTLS))
		c, err := s.tlsTo(t, e.caConfig(strings.Split(host, ":")[0]))
		if err != nil {
			t.Fatal(err)
		}
		conn = c
	case "transparent http":
		host = e.server.Addr()
		port := portOf(t, host)
		conn = serve(t, e.gateway, port, on(port, gateway.ServiceHTTP)).dial(t)
	}
	t.Cleanup(func() { _ = conn.Close() })
	_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
	_, err := io.WriteString(conn, requestLine+" HTTP/1.1\r\nHost: "+host+
		"\r\nConnection: keep-alive, Upgrade\r\nUpgrade: websocket\r\n"+extra+"\r\nearly\n")
	if err != nil {
		t.Fatal(err)
	}
	s := socket{conn: conn, r: bufio.NewReader(conn)}
	if s.resp, err = http.ReadResponse(s.r, nil); err != nil {
		t.Fatal(err)
	}
	return s
}

func (s socket) line(t *testing.T, want string) {
	t.Helper()
	if got, err := s.r.ReadString('\n'); got != want+"\n" {
		t.Fatalf("read %q, %v; want %q", got, err, want)
	}
}

// ends reads until the gateway has closed the connection.
func (s socket) ends(t *testing.T) {
	t.Helper()
	if _, err := io.Copy(io.Discard, s.r); err != nil && strings.Contains(err.Error(), "timeout") {
		t.Fatalf("the connection stayed open: %v", err)
	}
}

func TestWebSocket(t *testing.T) {
	t.Parallel()
	for _, entry := range socketEntries {
		t.Run(entry, func(t *testing.T) {
			t.Parallel()
			e := transparentEnv(t)
			e.up.respond = switching("websocket")
			s := e.dialSocket(entry, "")
			if s.resp.StatusCode != http.StatusSwitchingProtocols || s.resp.Header.Get("X-Seen") != "websocket" ||
				s.resp.Header.Get("Alt-Svc") != "" {
				t.Fatalf("got %d %v", s.resp.StatusCode, s.resp.Header)
			}
			// Bytes buffered behind the request, and behind the answer.
			s.line(t, "hello")
			s.line(t, "early")
			_, _ = io.WriteString(s.conn, "more\n")
			s.line(t, "more")
			_ = s.conn.Close()

			got := e.ended(gateway.ProtocolWebSocket)
			if got.Status != http.StatusSwitchingProtocols || got.Code != "" || got.Sent != 11 || got.Received != 17 {
				t.Errorf("summary %+v", got)
			}
			var decisions int
			for _, call := range e.decider.Calls() {
				op := call.Operation
				if op.Protocol != gateway.ProtocolWebSocket {
					continue
				}
				decisions++
				if op.Method != http.MethodGet || op.Path != "/ws" || !op.Inspected {
					t.Errorf("operation %+v", op)
				}
			}
			if decisions != 1 {
				t.Errorf("%d decisions", decisions)
			}
		})
	}
}

func TestWebSocketRules(t *testing.T) {
	t.Parallel()
	t.Run("a body limit cannot be carried out", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.decider.Set(func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
			return gateway.Verdict{Allow: true, Upgrade: true, MaxBody: 10}, nil
		})
		s := e.dialSocket("proxy", "")
		body, _ := io.ReadAll(s.resp.Body)
		wantRefusal(t, s.resp, string(body), http.StatusForbidden, "upgrade_rules")
		if e.up.count() != 0 {
			t.Error("the upstream was asked")
		}
	})
	t.Run("a credential is attached", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, gateway.WithCredentials(tokenCredentials{}))
		e.decider.Set(func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) {
			return gateway.Verdict{Allow: true, Upgrade: true, Credential: "api"}, nil
		})
		e.up.respond = switching("websocket")
		s := e.dialSocket("proxy", "Authorization: Bearer own\r\n")
		s.line(t, "hello")
		if r, _ := e.up.last(t); r.Header.Get("Authorization") != "Bearer api" {
			t.Errorf("Authorization %q", r.Header.Get("Authorization"))
		}
	})
	t.Run("the upstream declines", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		s := e.dialSocket("proxy", "")
		body := make([]byte, 2)
		if _, err := io.ReadFull(s.resp.Body, body); err != nil || s.resp.StatusCode != http.StatusOK || string(body) != "ok" {
			t.Errorf("got %d %q, %v", s.resp.StatusCode, body, err)
		}
	})
	t.Run("the upstream switches to something else", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		e.up.respond = switching("tcp")
		s := e.dialSocket("proxy", "")
		body, _ := io.ReadAll(s.resp.Body)
		wantRefusal(t, s.resp, string(body), http.StatusBadGateway, "upstream_error")
	})
	t.Run("idle", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, gateway.WithIdleTimeout(50*time.Millisecond))
		e.up.respond = switching("websocket")
		s := e.dialSocket("proxy", "")
		s.ends(t)
		if got := e.ended(gateway.ProtocolWebSocket); got.Code != "idle" {
			t.Errorf("code %q", got.Code)
		}
	})
	t.Run("transparent tls client without an upgrade over http2", func(t *testing.T) {
		t.Parallel()
		e := transparentEnv(t)
		port := portOf(t, e.server.TLSAddr())
		s := serve(t, e.gateway, port, on(port, gateway.ServiceTLS))
		c := s.client(t, &tls.Config{RootCAs: e.ca.Pool(), MinVersion: tls.VersionTLS12})
		if resp, _ := get(t, c, e.server.URL("/x")); resp.ProtoMajor != 2 {
			t.Errorf("HTTP/%d", resp.ProtoMajor)
		}
	})
}

type tokenCredentials struct{}

func (tokenCredentials) Attach(_ context.Context, _, ref string, out *http.Request) (func(int), error) {
	out.Header.Set("Authorization", "Bearer "+ref)
	return func(int) {}, nil
}
