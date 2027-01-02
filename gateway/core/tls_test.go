//nolint:bodyclose // the helpers close the bodies they return
package gateway_test

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"testing"
	"time"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/gateway/core/gatewaytest"
)

func TestStreamsPerConnectionAreLimited(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	conn, _ := e.connect("alice", e.server.TLSAddr())
	c := tls.Client(conn, &tls.Config{ServerName: gatewaytest.Host, RootCAs: e.ca.Pool(), NextProtos: []string{"h2"}, MinVersion: tls.VersionTLS12})
	// The client's preface and an empty SETTINGS frame.
	if _, err := io.WriteString(c, "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n\x00\x00\x00\x04\x00\x00\x00\x00\x00"); err != nil {
		t.Fatal(err)
	}
	header := make([]byte, 9)
	if _, err := io.ReadFull(c, header); err != nil || header[3] != 4 {
		t.Fatalf("no SETTINGS: %v %v", header, err)
	}
	settings := make([]byte, int(header[1])<<8|int(header[2]))
	if _, err := io.ReadFull(c, settings); err != nil {
		t.Fatal(err)
	}
	const maxConcurrentStreams = 3
	for ; len(settings) >= 6; settings = settings[6:] {
		if binary.BigEndian.Uint16(settings) == maxConcurrentStreams {
			if n := binary.BigEndian.Uint32(settings[2:]); n != 100 {
				t.Errorf("%d concurrent streams", n)
			}
			return
		}
	}
	t.Error("no stream limit announced")
}

// closed reads until the gateway closes the connection.
func closed(t *testing.T, r io.Reader) {
	t.Helper()
	_, err := io.ReadAll(r)
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		t.Fatal("the connection stayed open")
	}
}

func TestSlowAndBrokenHandshakes(t *testing.T) {
	t.Parallel()
	// A record header for a ClientHello, and one announcing far too much.
	const (
		partial   = "\x16\x03\x01\x02\x00\x01\x00"
		oversized = "\x16\x03\x01\xff\xff\x01\xff\xff\xff"
		tooLong   = "\x16\x03\x01\x00\x04\x01\xff\xff\xff"
	)
	for name, hello := range map[string]string{"nothing": "", "slow": partial, "oversized record": oversized, "oversized message": tooLong} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, gateway.WithReadHeaderTimeout(200*time.Millisecond))
			conn, reply := e.connect("alice", e.server.TLSAddr())
			if reply.StatusCode != http.StatusOK {
				t.Fatal(reply.Status)
			}
			_, _ = io.WriteString(conn, hello)
			closed(t, conn)
			if s := e.ended(gateway.ProtocolConnect); s.Status != http.StatusOK || e.up.count() != 0 {
				t.Errorf("summary %+v", s)
			}
		})
	}
}

// pieces writes a few bytes at a time.
type pieces struct{ net.Conn }

func (p pieces) Write(b []byte) (int, error) {
	for sent := 0; sent < len(b); {
		n, err := p.Conn.Write(b[sent:min(sent+7, len(b))])
		sent += n
		if err != nil {
			return sent, err
		}
	}
	return len(b), nil
}

func TestSplitClientHello(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	addr := e.server.TLSAddr()
	conn, _ := e.connect("alice", addr)
	c := tls.Client(pieces{conn}, &tls.Config{ServerName: gatewaytest.Host, RootCAs: e.ca.Pool(), MinVersion: tls.VersionTLS12})
	resp, body := send(t, c, "GET /x HTTP/1.1\r\nHost: "+addr+"\r\n\r\n")
	if resp.StatusCode != http.StatusOK || body != "ok" {
		t.Errorf("got %d %q", resp.StatusCode, body)
	}
}

// The header timeout does not reach HTTP/2; the idle timeout ends it.
func TestUnfinishedHTTP2Headers(t *testing.T) {
	t.Parallel()
	e := newEnv(t, gateway.WithIdleTimeout(300*time.Millisecond))
	conn, _ := e.connect("alice", e.server.TLSAddr())
	c := tls.Client(conn, &tls.Config{ServerName: gatewaytest.Host, RootCAs: e.ca.Pool(), NextProtos: []string{"h2"}, MinVersion: tls.VersionTLS12})
	// The preface, SETTINGS, and HEADERS without END_HEADERS.
	if _, err := io.WriteString(c, "PRI * HTTP/2.0\r\n\r\nSM\r\n\r\n\x00\x00\x00\x04\x00\x00\x00\x00\x00"+
		"\x00\x00\x01\x01\x00\x00\x00\x00\x01\x82"); err != nil {
		t.Fatal(err)
	}
	closed(t, c)
	if e.up.count() != 0 {
		t.Error("the upstream was reached")
	}
}

func TestSlowHeadersInsideAConnection(t *testing.T) {
	t.Parallel()
	// The limit is also that of the handshake, which has to succeed.
	e := newEnv(t, gateway.WithReadHeaderTimeout(2*time.Second))
	conn, _ := e.connect("alice", e.server.TLSAddr())
	c := tlsClient(t, conn, gatewaytest.Host)
	if _, err := io.WriteString(c, "GET /x HTTP/1.1\r\nHost: "); err != nil {
		t.Fatal(err)
	}
	closed(t, c)
	if e.up.count() != 0 {
		t.Error("the upstream was reached")
	}
}

func TestBodyThatBreaksWhileDigested(t *testing.T) {
	t.Parallel()
	for name, tt := range map[string]struct {
		framing string
		closes  bool // the client gives up; otherwise it stays
		codes   []string
	}{
		"cut short":   {"Content-Length: 50\r\n\r\npartial", true, []string{"bad_request", "client_gone"}},
		"bad framing": {"Transfer-Encoding: chunked\r\n\r\n7\r\npartial\r\nzz\r\n", false, []string{"bad_request"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			digested := make(chan error, 1)
			e := newEnv(t, gateway.WithDecider(gatewaytest.NewDecider(
				func(ctx context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
					_, err := op.BodyDigest(ctx, 100)
					digested <- err
					return gateway.Verdict{Allow: true}, nil // in spite of it
				})))
			conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", e.proxy.Addr())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = conn.Close() })
			_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
			_, err = io.WriteString(conn, "POST "+e.server.PlainURL("/x")+" HTTP/1.1\r\nHost: x\r\n"+
				"Proxy-Authorization: Basic YWxpY2U6YWxpY2U=\r\n"+tt.framing)
			if err != nil {
				t.Fatal(err)
			}
			if tcp, ok := conn.(*net.TCPConn); ok && tt.closes {
				_ = tcp.CloseWrite()
			}
			if err := <-digested; err == nil {
				t.Error("a digest of part of the body was given")
			}
			if s := e.ended(gateway.ProtocolHTTP); !slices.Contains(tt.codes, s.Code) {
				t.Errorf("summary %+v", s)
			}
			if e.up.count() != 0 {
				t.Error("the upstream was reached")
			}
		})
	}
}
