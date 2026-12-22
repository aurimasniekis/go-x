package natsoutbox_test

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// fakeServer speaks enough of the NATS protocol over an in-memory pipe to run
// the real client: connect, ping, subscribe and request/reply publishes.
type fakeServer struct {
	maxPayload int
	nonce      string
	// ack answers a publish: the reply payload, "" for no responders, or
	// "-" for silence.
	ack func(subject string) string

	mu      sync.Mutex
	conns   []net.Conn
	connect map[string]any
	pubs    []string // header block and payload of each publish
}

func newServer(tb testing.TB) *fakeServer {
	tb.Helper()
	s := &fakeServer{
		maxPayload: 1024,
		ack:        func(string) string { return `{"stream":"EVENTS","seq":1}` },
	}
	tb.Cleanup(s.close)
	return s
}

// InProcessConn implements nats.InProcessConnProvider.
func (s *fakeServer) InProcessConn() (net.Conn, error) {
	client, server := net.Pipe()
	s.mu.Lock()
	s.conns = append(s.conns, server)
	s.mu.Unlock()
	go s.serve(server)
	return client, nil
}

func (s *fakeServer) close() {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.conns {
		_ = c.Close()
	}
}

func (s *fakeServer) published() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.pubs...)
}

func (s *fakeServer) connectInfo() map[string]any {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.connect
}

func (s *fakeServer) serve(conn net.Conn) {
	// A pipe has no buffer, so writes must not block the reading loop.
	out := make(chan string, 64)
	defer close(out)
	go func() {
		for line := range out {
			if _, err := io.WriteString(conn, line); err != nil {
				_ = conn.Close()
			}
		}
	}()
	out <- fmt.Sprintf("INFO {\"server_id\":\"fake\",\"version\":\"2.11.0\",\"proto\":1,\"headers\":true,\"max_payload\":%d,\"nonce\":%q}\r\n", s.maxPayload, s.nonce)

	r := bufio.NewReader(conn)
	sid := ""
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return
		}
		op, rest, _ := strings.Cut(strings.TrimRight(line, "\r\n"), " ")
		switch op {
		case "CONNECT":
			s.mu.Lock()
			_ = json.Unmarshal([]byte(rest), &s.connect)
			s.mu.Unlock()
		case "PING":
			out <- "PONG\r\n"
		case "SUB":
			f := strings.Fields(rest)
			sid = f[len(f)-1]
		case "HPUB": // subject reply header-length total-length
			f := strings.Fields(rest)
			n, err := strconv.Atoi(f[len(f)-1])
			if err != nil {
				return
			}
			body := make([]byte, n+2)
			if _, err := io.ReadFull(r, body); err != nil {
				return
			}
			s.mu.Lock()
			s.pubs = append(s.pubs, string(body[:n]))
			s.mu.Unlock()
			switch reply := s.ack(f[0]); reply {
			case "-":
			case "":
				const status = "NATS/1.0 503\r\n\r\n"
				out <- fmt.Sprintf("HMSG %s %s %d %d\r\n%s\r\n", f[1], sid, len(status), len(status), status)
			default:
				out <- fmt.Sprintf("MSG %s %s %d\r\n%s\r\n", f[1], sid, len(reply), reply)
			}
		}
	}
}
