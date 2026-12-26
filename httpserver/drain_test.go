package httpserver_test

import (
	"bufio"
	"context"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/httpserver"
)

// closed starts reading conn and returns a channel that receives the error
// that ends the read: the server closing the connection.
func closed(conn net.Conn) <-chan error {
	ch := make(chan error, 1)
	go func() {
		_, err := io.Copy(io.Discard, conn)
		if err == nil {
			err = io.EOF
		}
		ch <- err
	}()
	return ch
}

func isClosed(ch <-chan error) bool {
	select {
	case <-ch: //nolint:errcheck // only whether the read ended matters
		return true
	default:
		return false
	}
}

func dialPipe(t *testing.T, ln *pipeListener) net.Conn {
	t.Helper()
	conn, err := ln.dial(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	return conn
}

func send(t *testing.T, conn net.Conn, s string) {
	t.Helper()
	if _, err := io.WriteString(conn, s); err != nil {
		t.Fatalf("write %q: %v", s, err)
	}
}

func response(t *testing.T, conn net.Conn) *http.Response {
	t.Helper()
	resp, err := http.ReadResponse(bufio.NewReader(conn), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = resp.Body.Close() })
	return resp
}

// The bubble's clock does not move while the test is running, so whatever has
// happened after synctest.Wait happened because draining started, not because
// net/http or the group gave up waiting.
func TestGroupDrainClosesSilentAndEndsStreams(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		cause := make(chan error, 1)
		h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			ctx, cancel := httpserver.StreamContext(r.Context())
			defer cancel()
			_, _ = io.WriteString(w, "data: first\n\n")
			_ = http.NewResponseController(w).Flush()
			<-ctx.Done()
			if r.Context().Err() != nil {
				t.Error("the request context should stay alive during the drain")
			}
			late, lateCancel := httpserver.StreamContext(r.Context())
			defer lateCancel()
			if late.Err() == nil {
				t.Error("a StreamContext made while draining should be canceled")
			}
			cause <- context.Cause(ctx)
		})
		var mu sync.Mutex
		var states []http.ConnState
		srv := httpserver.New(h, httpserver.Config{})
		srv.ConnState = func(_ net.Conn, s http.ConnState) {
			if s == http.StateNew || s == http.StateClosed {
				mu.Lock()
				states = append(states, s)
				mu.Unlock()
			}
		}
		ln := newPipeListener()
		g := &httpserver.Group{ShutdownTimeout: time.Hour}
		g.AddListener("a", srv, ln)
		ctx, cancel := context.WithCancel(t.Context())
		done := start(ctx, t, g)

		stream := dialPipe(t, ln)
		send(t, stream, "GET / HTTP/1.1\r\nHost: x\r\n\r\n")
		resp := response(t, stream) //nolint:bodyclose // closed by the helper
		body := make(chan string, 1)
		go func() {
			b, _ := io.ReadAll(resp.Body)
			body <- string(b)
		}()
		silent := closed(dialPipe(t, ln))
		synctest.Wait()
		if isClosed(silent) {
			t.Fatal("silent connection closed before draining")
		}

		cancel()
		synctest.Wait()
		if !isClosed(silent) {
			t.Error("silent connection still open after draining started")
		}
		if err := <-cause; !errors.Is(err, httpserver.ErrDraining) {
			t.Errorf("cause = %v, want ErrDraining", err)
		}
		if got := <-body; got != "data: first\n\n" {
			t.Errorf("body = %q", got)
		}
		if err := <-done; err != nil {
			t.Fatalf("Run = %v, want nil", err)
		}
		synctest.Wait()
		mu.Lock()
		got := states
		mu.Unlock()
		if len(got) != 4 { // new and closed, for both connections
			t.Errorf("own ConnState saw %v", got)
		}
	})
}

// A TLS connection without a request is closed after its handshake too.
func TestGroupDrainClosesSilentTLS(t *testing.T) {
	t.Parallel()
	cert, pool := selfSigned(t) // made outside the bubble's fake clock
	synctest.Test(t, func(t *testing.T) {
		ln := newPipeListener()
		g := &httpserver.Group{ShutdownTimeout: time.Hour}
		g.AddListener("a", httpserver.New(text("x"), httpserver.Config{
			TLS: &tls.Config{Certificates: []tls.Certificate{cert}},
		}), ln)
		ctx, cancel := context.WithCancel(t.Context())
		done := start(ctx, t, g)

		conn := tls.Client(dialPipe(t, ln), &tls.Config{
			RootCAs: pool, ServerName: "127.0.0.1", MinVersion: tls.VersionTLS12,
			// The bubble starts in 2000, before the certificate is valid.
			Time: func() time.Time { return cert.Leaf.NotBefore.Add(time.Minute) },
		})
		if err := conn.HandshakeContext(t.Context()); err != nil {
			t.Fatal(err)
		}
		silent := closed(conn)
		synctest.Wait()
		cancel()
		synctest.Wait()
		if !isClosed(silent) {
			t.Error("silent TLS connection still open after draining started")
		}
		if err := <-done; err != nil {
			t.Fatalf("Run = %v, want nil", err)
		}
	})
}

func TestStreamContextOutsideGroup(t *testing.T) {
	t.Parallel()
	ctx, cancel := httpserver.StreamContext(t.Context())
	if ctx.Err() != nil {
		t.Fatal("canceled before cancel")
	}
	cancel()
	if cause := context.Cause(ctx); !errors.Is(cause, context.Canceled) {
		t.Errorf("cause = %v", cause)
	}
}

func TestStreamContextReleasedBeforeDrain(t *testing.T) {
	t.Parallel()
	var g httpserver.Group
	got := make(chan context.Context, 1)
	g.Add("a", httpserver.New(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, cancel := httpserver.StreamContext(r.Context())
		cancel()
		got <- ctx
		_, _ = io.Copy(w, strings.NewReader("ok"))
	}), httpserver.Config{Addr: loopback}))
	if err := g.Listen(t.Context()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := start(ctx, t, &g)
	get(t, http.DefaultClient, "http://"+g.Addr("a").String()+"/")
	stream := <-got
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if cause := context.Cause(stream); !errors.Is(cause, context.Canceled) {
		t.Errorf("cause = %v", cause)
	}
}
