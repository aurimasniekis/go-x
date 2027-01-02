//nolint:bodyclose // the helpers read and close the bodies
package gateway_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/gateway/core/gatewaytest"
)

// held answers "ok" and then holds the response open, so that the gateway has
// passed on the bytes and does not yet know that there are no more. length is
// what it states, or "".
func held(length string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if length != "" {
			w.Header().Set("Content-Length", length)
		}
		_, _ = io.WriteString(w, "ok")
		_ = http.NewResponseController(w).Flush()
		<-r.Context().Done()
	}
}

// refuseRequests refuses every request from now on, and no connection.
func refuseRequests(e *env) {
	e.decider.Set(func(_ context.Context, op gateway.Operation, _ bool) (gateway.Verdict, error) {
		return gateway.Verdict{Allow: op.Protocol == gateway.ProtocolConnect, Code: "now_refused"}, nil
	})
}

// endRecord is the last end record of a request.
func endRecord(t *testing.T, e *env) audit.Event {
	t.Helper()
	events := e.audit.Events()
	slices.Reverse(events)
	for i := range events {
		if ev := &events[i]; ev.Details["method"] != nil && ev.Action != "gateway.allow" && ev.Action != "gateway.deny" {
			return *ev
		}
	}
	t.Fatalf("no end record in %+v", events)
	return audit.Event{}
}

// ends are what a client and the application can do to a flow.
func ends(e *env) map[string]func() {
	return map[string]func(){
		"invalidate": func() { refuseRequests(e); e.gateway.Invalidate() },
		"disconnect": func() { e.gateway.Disconnect("alice") },
		"cut":        func() { e.gateway.CutWhere(func(gateway.Flow) bool { return true }) },
	}
}

// A client of HTTP/1 that has the stated length has the whole response, so
// neither leaving nor a cut after that makes it a canceled one.
func TestAResponseTheClientHasIsComplete(t *testing.T) {
	t.Parallel()
	for _, way := range []string{"endpoint", "inspected"} {
		for _, then := range []string{"leave", "invalidate", "disconnect", "cut"} {
			t.Run(way+" "+then, func(t *testing.T) {
				t.Parallel()
				e := newEnv(t)
				e.up.respond = held("2")
				var conn net.Conn
				request := "GET /api/x HTTP/1.1\r\nHost: g\r\nAuthorization: Bearer alice\r\n\r\n"
				if way == "inspected" {
					c, reply := e.connect("alice", e.server.TLSAddr())
					if reply.StatusCode != http.StatusOK {
						t.Fatalf("CONNECT: %d", reply.StatusCode)
					}
					conn = tlsClient(t, c, gatewaytest.Host)
					request = "GET /x HTTP/1.1\r\nHost: " + e.server.TLSAddr() + "\r\n\r\n"
				} else {
					var err error
					conn, err = new(net.Dialer).DialContext(t.Context(), "tcp", api(t, e).server.Listener.Addr().String())
					if err != nil {
						t.Fatal(err)
					}
					_ = conn.SetDeadline(time.Now().Add(20 * time.Second))
				}
				defer func() { _ = conn.Close() }()
				if resp, body := send(t, conn, request); resp.StatusCode != http.StatusOK || body != "ok" {
					t.Fatalf("%d %q", resp.StatusCode, body)
				}
				if then == "leave" {
					_ = conn.Close()
				} else {
					ends(e)[then]()
				}
				if s := e.ended(gateway.ProtocolHTTP); s.Code != "" || s.Status != http.StatusOK || s.Received != 2 {
					t.Errorf("summary %+v", s)
				}
				if ev := endRecord(t, e); ev.Action != "gateway.end" || ev.Reason != "" {
					t.Errorf("record %+v", ev)
				}
				// The connection is as good as it was.
				if then == "invalidate" {
					resp, body := send(t, conn, request)
					wantRefusal(t, resp, body, http.StatusForbidden, "now_refused")
				}
			})
		}
	}
}

// Where the server still has to mark the end of a response, the client does not
// have it, even when it has every byte of the body.
func TestAResponseWithoutItsEndIsCancelled(t *testing.T) {
	t.Parallel()
	codes := map[string]string{"leave": "client_gone", "invalidate": "revoked", "disconnect": "disconnected", "cut": "cut"}
	// HTTP/2 marks the end of a stream, whatever length was stated; HTTP/1
	// without a length marks it with the last chunk.
	for name, length := range map[string]string{"http2 stated length": "2", "http2 no length": "", "http1 no length": ""} {
		for then, code := range codes {
			t.Run(name+" "+then, func(t *testing.T) {
				t.Parallel()
				e := newEnv(t)
				e.up.respond = held(length)
				client, url := e.client("alice"), e.server.URL("/x")
				if name == "http1 no length" {
					url = e.server.PlainURL("/x")
				}
				ctx, leave := context.WithCancel(t.Context())
				defer leave()
				req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
				if err != nil {
					t.Fatal(err)
				}
				resp, err := client.Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = resp.Body.Close() }()
				if want := map[byte]int{'1': 1, '2': 2}[name[4]]; resp.ProtoMajor != want {
					t.Fatalf("HTTP/%d", resp.ProtoMajor)
				}
				if _, err := io.ReadFull(resp.Body, make([]byte, 2)); err != nil {
					t.Fatal(err)
				}
				if then == "leave" {
					leave()
				} else {
					ends(e)[then]()
					if _, err := io.ReadAll(resp.Body); err == nil {
						t.Error("the cut response read as complete")
					}
				}
				if s := e.ended(gateway.ProtocolHTTP); s.Code != code {
					t.Errorf("summary %+v", s)
				}
				if ev := endRecord(t, e); ev.Action != "gateway.cancel" || ev.Reason != code {
					t.Errorf("record %+v", ev)
				}
			})
		}
	}
}

// flushHook runs around the flush of a response.
type flushHook struct {
	http.ResponseWriter
	hook func(flush func() error) error
}

func (w flushHook) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w flushHook) FlushError() error {
	return w.hook(http.NewResponseController(w.ResponseWriter).Flush)
}

// A response without a body is its headers: they are all of it once flushed,
// and a flush that fails has not passed them on.
func TestAResponseWithoutABody(t *testing.T) {
	t.Parallel()
	statuses := map[string]int{"HEAD": http.StatusOK, "204": http.StatusNoContent, "304": http.StatusNotModified, "empty": http.StatusOK}
	cases := map[string]struct {
		flush  func(cut func(), flush func() error) error
		code   string
		action string
	}{
		"cut after the flush": {
			flush:  func(cut func(), flush func() error) error { err := flush(); cut(); return err },
			action: "gateway.end",
		},
		"the flush fails": {
			flush:  func(func(), func() error) error { return errors.New("no") },
			code:   "client_gone",
			action: "gateway.cancel",
		},
		"cut, and the flush fails": {
			flush:  func(cut func(), _ func() error) error { cut(); return errors.New("no") },
			code:   "cut",
			action: "gateway.cancel",
		},
	}
	for kind, status := range statuses {
		for name, tt := range cases {
			t.Run(kind+" "+name, func(t *testing.T) {
				t.Parallel()
				e := newEnv(t)
				e.up.respond = func(w http.ResponseWriter, _ *http.Request) {
					if kind == "empty" {
						w.Header().Set("Content-Length", "0")
					}
					w.WriteHeader(status)
				}
				cut := func() { e.gateway.CutWhere(func(gateway.Flow) bool { return true }) }
				server := wrapped(t, api(t, e).handler, func(w http.ResponseWriter, r *http.Request, next http.Handler) {
					next.ServeHTTP(flushHook{w, func(flush func() error) error { return tt.flush(cut, flush) }}, r)
				})
				method := http.MethodGet
				if kind == "HEAD" {
					method = http.MethodHead
				}
				conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", server.Listener.Addr().String())
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = conn.Close() }()
				if _, err := io.WriteString(conn, method+" /api/x HTTP/1.1\r\nHost: g\r\nAuthorization: Bearer alice\r\n\r\n"); err != nil {
					t.Fatal(err)
				}
				if s := e.ended(gateway.ProtocolHTTP); s.Code != tt.code {
					t.Errorf("summary %+v", s)
				}
				if ev := endRecord(t, e); ev.Action != tt.action || ev.Reason != tt.code {
					t.Errorf("record %+v", ev)
				}
			})
		}
	}
}

// A Decider may stop reading a body where its limit is, which can be where the
// server reaches the end of it. A cut of the request then leaves the
// connection to the requests that follow.
func TestACutWithABodyThatWasOnlyPeekedKeepsTheConnection(t *testing.T) {
	t.Parallel()
	for _, when := range []string{"while the credential is attached", "after the refusal"} {
		t.Run(when, func(t *testing.T) {
			t.Parallel()
			var e *env
			during := when == "while the credential is attached"
			sink := &hookSink{}
			e = newEnv(t, gateway.WithAudit(audit.New(sink)), gateway.WithCredentials(attaching(
				func(ctx context.Context, _, _ string, _ *http.Request) (func(int), error) {
					if during && ctx.Err() == nil {
						e.gateway.Invalidate()
						<-ctx.Done()
					}
					return nil, errors.New("no credential")
				})))
			var refusing atomic.Bool
			redecided := make(chan struct{}, 1)
			e.decider.Set(func(ctx context.Context, op gateway.Operation, first bool) (gateway.Verdict, error) {
				if !first {
					redecided <- struct{}{}
					return gateway.Verdict{Code: "now_refused"}, nil
				}
				if refusing.Load() {
					return gateway.Verdict{Code: "now_refused"}, nil
				}
				if _, err := op.BodyDigest(ctx, 2); !errors.Is(err, gateway.ErrBodyTooLarge) {
					t.Errorf("digest: %v", err)
				}
				return gateway.Verdict{Allow: true, Credential: "c"}, nil
			})
			sink.hook = func() {
				if !during {
					e.gateway.Invalidate()
					<-redecided
					// The flow is cut by now, or is cut here.
					e.gateway.CutWhere(func(gateway.Flow) bool { return true })
				}
				refusing.Store(true)
			}
			var cuts atomic.Int32
			returned := make(chan struct{}, 2)
			server := wrapped(t, e.gateway, func(w http.ResponseWriter, r *http.Request, next http.Handler) {
				// A handler returns only when its cutting has run or
				// cannot run any more.
				defer func() { returned <- struct{}{} }()
				next.ServeHTTP(deadlineWriter{w, &cuts}, r)
			})
			request := "POST http://" + e.server.Addr() + "/x HTTP/1.1\r\nHost: " + e.server.Addr() +
				"\r\nProxy-Authorization: Basic YWxpY2U6YWxpY2U=\r\nTransfer-Encoding: chunked\r\n\r\n3\r\nabc\r\n0\r\n\r\n"
			resp, _, conn := raw(t, server.Listener.Addr().String(), request)
			if resp.StatusCode != http.StatusForbidden {
				t.Fatalf("status %d", resp.StatusCode)
			}
			<-returned
			if n := cuts.Load(); n != 0 {
				t.Errorf("the cut set %d deadlines on a body that had been read", n)
			}
			resp, body := send(t, conn, request)
			wantRefusal(t, resp, body, http.StatusForbidden, "now_refused")
		})
	}
}
