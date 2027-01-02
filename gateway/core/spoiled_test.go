//nolint:bodyclose // the helpers read and close the bodies
package gateway_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
)

// atEndOfBody runs a function when the server has found the end of a request
// body, before the reader is told: the server reads the connection itself from
// then on, and the gateway does not know that yet.
type atEndOfBody struct {
	io.ReadCloser
	once sync.Once
	run  func()
}

func (b *atEndOfBody) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, io.EOF) {
		b.once.Do(b.run)
	}
	return n, err
}

// readDeadlines notes the read deadlines that are set on a response.
type readDeadlines struct {
	http.ResponseWriter
	set   *atomic.Int32
	first func() // if set, runs after the first one
}

func (w readDeadlines) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w readDeadlines) SetReadDeadline(at time.Time) error {
	err := http.NewResponseController(w.ResponseWriter).SetReadDeadline(at)
	if w.set.Add(1) == 1 && w.first != nil {
		w.first()
	}
	return err
}

// spoiling serves the endpoint "api" and, for the request to /api/first, runs
// spoil at the end of the body and waits for the read deadline it leads to.
func spoiling(t *testing.T, e *env, spoil func()) *httptest.Server {
	t.Helper()
	return wrapped(t, api(t, e).handler, func(w http.ResponseWriter, r *http.Request, next http.Handler) {
		if r.URL.Path == "/api/first" {
			failed := make(chan struct{})
			w = readDeadlines{ResponseWriter: w, set: new(atomic.Int32), first: func() { close(failed) }}
			r.Body = &atEndOfBody{ReadCloser: r.Body, run: func() {
				spoil()
				select {
				case <-failed:
				case <-time.After(10 * time.Second):
					t.Error("no read deadline was set")
				}
			}}
		}
		next.ServeHTTP(w, r)
	})
}

// wantClosed checks that a refusal ends the connection and that nothing is
// answered on it afterwards.
func wantClosed(t *testing.T, resp *http.Response, conn net.Conn) {
	t.Helper()
	if !resp.Close {
		t.Error("the connection was kept")
	}
	// The write fails or the read does.
	_, _ = io.WriteString(conn, "GET /api/later HTTP/1.1\r\nHost: g\r\nAuthorization: Bearer alice\r\n\r\n")
	if n, err := conn.Read(make([]byte, 1)); err == nil {
		t.Errorf("read %d bytes more", n)
	}
}

var bodies = map[string]string{
	"stated length": "Content-Length: 3\r\n\r\nabc",
	"chunked":       "Transfer-Encoding: chunked\r\n\r\n3\r\nabc\r\n0\r\n\r\n",
}

const firstRequest = "POST /api/first HTTP/1.1\r\nHost: g\r\nAuthorization: Bearer alice\r\n"

// A cut that falls between the server's end of a body and the gateway's note of
// it fails the server's own read. The connection cannot be used after that, so
// it is closed, instead of refusing every later request as from a client that
// has left.
func TestACutAsTheBodyEndsClosesTheConnection(t *testing.T) {
	t.Parallel()
	for name, body := range bodies {
		for _, then := range []string{"disconnect", "cut"} {
			t.Run(name+" "+then, func(t *testing.T) {
				t.Parallel()
				e := newEnv(t)
				server := spoiling(t, e, ends(e)[then])
				e.decider.Set(func(ctx context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
					_, _ = op.BodyDigest(ctx, 100)
					return gateway.Verdict{Allow: true}, nil
				})
				resp, _, conn := raw(t, server.Listener.Addr().String(), firstRequest+body)
				if resp.StatusCode != http.StatusForbidden {
					t.Fatalf("status %d", resp.StatusCode)
				}
				wantClosed(t, resp, conn)
			})
		}
	}
}

// The same holds for a read for BodyDigest that is given up as the body ends,
// whatever the request is then refused for.
func TestADigestGivenUpAsTheBodyEndsClosesTheConnection(t *testing.T) {
	t.Parallel()
	for name, body := range bodies {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			server := spoiling(t, e, cancel)
			e.decider.Set(func(_ context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
				_, _ = op.BodyDigest(ctx, 100)
				return gateway.Verdict{Allow: true, MaxBody: -1}, nil
			})
			resp, _, conn := raw(t, server.Listener.Addr().String(), firstRequest+body)
			if resp.StatusCode < http.StatusBadRequest {
				t.Fatalf("status %d", resp.StatusCode)
			}
			wantClosed(t, resp, conn)
		})
	}
}

// Once a request has been read, the server reads the connection itself. A read
// deadline set for a refusal would fail that read if recording the refusal took
// long, and with it every later request, so none is set.
func TestARefusalOfAReadRequestSetsNoDeadline(t *testing.T) {
	t.Parallel()
	get := "GET /api/x HTTP/1.1\r\nHost: g\r\nAuthorization: Bearer alice\r\n\r\n"
	post := "POST /api/x HTTP/1.1\r\nHost: g\r\nAuthorization: Bearer alice\r\nContent-Length: 3\r\n\r\nabc"
	cases := map[string]struct {
		request string
		verdict gateway.Verdict
	}{
		"denied":                      {request: get, verdict: gateway.Verdict{}},
		"denied, body read":           {request: post, verdict: gateway.Verdict{}},
		"refused before upstream":     {request: get, verdict: gateway.Verdict{Allow: true, Credential: "c"}},
		"credential fails":            {request: get, verdict: gateway.Verdict{Allow: true, Credential: "d"}},
		"upstream fails":              {request: get, verdict: gateway.Verdict{Allow: true}},
		"upstream fails, body sent":   {request: post, verdict: gateway.Verdict{Allow: true}},
		"upstream response too large": {request: get, verdict: gateway.Verdict{Allow: true, MaxResponse: 1}},
	}
	for name, tt := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var options []gateway.Option
			if name == "credential fails" {
				options = append(options, gateway.WithCredentials(attaching(
					func(context.Context, string, string, *http.Request) (func(int), error) {
						return nil, errors.New("no credential")
					})))
			}
			e := newEnv(t, options...)
			e.up.respond = func(w http.ResponseWriter, r *http.Request) {
				_, _ = io.Copy(io.Discard, r.Body)
				if name == "upstream response too large" {
					w.Header().Set("Content-Length", "2")
					_, _ = io.WriteString(w, "ok")
					return
				}
				panic(http.ErrAbortHandler)
			}
			e.decider.Set(func(ctx context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
				if name == "denied, body read" {
					_, _ = op.BodyDigest(ctx, 100)
				}
				return tt.verdict, nil
			})
			set := new(atomic.Int32)
			server := wrapped(t, api(t, e).handler, func(w http.ResponseWriter, r *http.Request, next http.Handler) {
				next.ServeHTTP(readDeadlines{ResponseWriter: w, set: set}, r)
			})
			resp, _, conn := raw(t, server.Listener.Addr().String(), tt.request)
			if resp.StatusCode < http.StatusBadRequest || resp.Close {
				t.Fatalf("status %d, close %t", resp.StatusCode, resp.Close)
			}
			// The handler has returned once the next request is answered.
			send(t, conn, strings.Replace(tt.request, "/api/x", "/api/y", 1))
			if n := set.Load(); n != 0 {
				t.Errorf("%d read deadlines", n)
			}
		})
	}
}

// A BodyDigest whose context is done has nothing to interrupt in a request
// without a body.
func TestADigestWithoutABodySetsNoDeadline(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	done, cancel := context.WithCancel(t.Context())
	cancel()
	e.decider.Set(func(_ context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
		_, _ = op.BodyDigest(done, 100)
		return gateway.Verdict{Allow: true}, nil
	})
	set := new(atomic.Int32)
	server := wrapped(t, api(t, e).handler, func(w http.ResponseWriter, r *http.Request, next http.Handler) {
		next.ServeHTTP(readDeadlines{ResponseWriter: w, set: set}, r)
	})
	request := "GET /api/x HTTP/1.1\r\nHost: g\r\nAuthorization: Bearer alice\r\n\r\n"
	_, _, conn := raw(t, server.Listener.Addr().String(), request)
	// Which of two ready cases the interrupt takes varies.
	for range 30 {
		if resp, body := send(t, conn, request); resp.StatusCode != http.StatusOK {
			t.Fatalf("%d %q", resp.StatusCode, body)
		}
	}
	if n := set.Load(); n != 0 {
		t.Errorf("%d read deadlines", n)
	}
}

// A response with a stated length is whole with its last byte, whether or not
// the upstream ends it: the client's next request on the connection is served,
// and what the upstream still holds open is given up.
func TestAWholeResponseDoesNotWaitForTheUpstream(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	givenUp := make(chan struct{}, 2) // one for each request
	e.up.respond = func(w http.ResponseWriter, r *http.Request) {
		held("2")(w, r)
		givenUp <- struct{}{}
	}
	request := "GET /api/x HTTP/1.1\r\nHost: g\r\nAuthorization: Bearer alice\r\n\r\n"
	resp, body, conn := raw(t, api(t, e).server.Listener.Addr().String(), request)
	for i := range 2 {
		if i > 0 {
			resp, body = send(t, conn, request)
		}
		if resp.StatusCode != http.StatusOK || body != "ok" {
			t.Fatalf("%d %q", resp.StatusCode, body)
		}
		if s := e.ended(gateway.ProtocolHTTP); s.Code != "" || s.Received != 2 {
			t.Errorf("summary %+v", s)
		}
		if ev := endRecord(t, e); ev.Action != "gateway.end" {
			t.Errorf("record %+v", ev)
		}
		select {
		case <-givenUp:
		case <-time.After(10 * time.Second):
			t.Fatal("the upstream's response is still open")
		}
	}
}

// Over HTTP/2 the server marks the end of a 204 after the handler returns, so a
// cut after the headers were flushed still breaks the response.
func TestAnHTTP2ResponseWithoutABodyIsCutBeforeItsEnd(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.up.respond = func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) }
	h := api(t, e).handler
	server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h.ServeHTTP(flushHook{w, func(flush func() error) error {
			err := flush()
			e.gateway.CutWhere(func(gateway.Flow) bool { return true })
			return err
		}}, r)
	}))
	server.EnableHTTP2 = true
	server.StartTLS()
	t.Cleanup(server.Close)
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, server.URL+"/api/x", nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer alice")
	// The client sees the reset before or after the headers.
	if resp, err := server.Client().Do(req); err == nil {
		if _, err := io.ReadAll(resp.Body); err == nil {
			t.Error("the cut response read as complete")
		}
		_ = resp.Body.Close()
	}
	if s := e.ended(gateway.ProtocolHTTP); s.Code != "cut" {
		t.Errorf("summary %+v", s)
	}
	if ev := endRecord(t, e); ev.Action != "gateway.cancel" || ev.Reason != "cut" {
		t.Errorf("record %+v", ev)
	}
}
