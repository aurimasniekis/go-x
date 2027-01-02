//nolint:bodyclose // the helpers read and close the bodies
package gateway_test

import (
	"context"
	"net/http"
	"net/netip"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
)

type panickingResolver struct{}

func (panickingResolver) LookupNetIP(context.Context, string, string) ([]netip.Addr, error) {
	panic("resolver")
}

// deadlineWriter counts the deadlines that a cut sets, through the writer the
// gateway is given; those of net/http itself do not pass it.
type deadlineWriter struct {
	http.ResponseWriter
	cuts *atomic.Int32
}

func (w deadlineWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w deadlineWriter) note(at time.Time) {
	if at.Equal(time.Unix(1, 0)) {
		w.cuts.Add(1)
	}
}

func (w deadlineWriter) SetReadDeadline(at time.Time) error {
	w.note(at)
	return http.NewResponseController(w.ResponseWriter).SetReadDeadline(at)
}

func (w deadlineWriter) SetWriteDeadline(at time.Time) error {
	w.note(at)
	return http.NewResponseController(w.ResponseWriter).SetWriteDeadline(at)
}

// hookSink calls a function at the first end record of a request, which is
// after its response has been sent and before its handler returns.
type hookSink struct {
	once sync.Once
	hook func()
}

func (s *hookSink) Write(_ context.Context, ev audit.Event) error {
	if ev.Action != "gateway.allow" && ev.Action != "gateway.deny" && ev.Details["method"] != nil {
		s.once.Do(s.hook)
	}
	return nil
}

func TestACutAfterTheResponseKeepsTheConnection(t *testing.T) {
	t.Parallel()
	for _, way := range []string{"proxy", "endpoint"} {
		t.Run(way, func(t *testing.T) {
			t.Parallel()
			sink := &hookSink{}
			e := newEnv(t, gateway.WithAudit(audit.New(sink)))
			redecided := make(chan struct{})
			e.decider.Set(func(_ context.Context, _ gateway.Operation, first bool) (gateway.Verdict, error) {
				if !first {
					close(redecided)
					return gateway.Verdict{Code: "now_refused"}, nil
				}
				return gateway.Verdict{Allow: true}, nil
			})
			sink.hook = func() {
				e.gateway.Invalidate()
				select {
				case <-redecided:
				case <-time.After(10 * time.Second):
					t.Error("no re-decision")
				}
				// The flow is cut by now, or is cut here.
				e.gateway.CutWhere(func(gateway.Flow) bool { return true })
				e.decider.Set(allow(gateway.Verdict{Code: "now_refused"}))
			}

			var handler http.Handler = e.gateway
			request := "GET http://" + e.server.Addr() + "/x HTTP/1.1\r\nHost: " + e.server.Addr() + "\r\nProxy-Authorization: Basic YWxpY2U6YWxpY2U=\r\n\r\n"
			if way == "endpoint" {
				handler = api(t, e).handler
				request = "GET /api/x HTTP/1.1\r\nHost: g\r\nAuthorization: Bearer alice\r\n\r\n"
			}
			var cuts atomic.Int32
			returned := make(chan struct{}, 2)
			server := wrapped(t, handler, func(w http.ResponseWriter, r *http.Request, next http.Handler) {
				// A handler returns only when its cutting has run or
				// cannot run any more.
				defer func() { returned <- struct{}{} }()
				next.ServeHTTP(deadlineWriter{w, &cuts}, r)
			})
			resp, body, conn := raw(t, server.Listener.Addr().String(), request)
			if resp.StatusCode != http.StatusOK || body != "ok" {
				t.Fatalf("%d %q", resp.StatusCode, body)
			}
			<-returned
			if n := cuts.Load(); n != 0 {
				t.Errorf("the cut set %d deadlines on a finished response", n)
			}
			resp, body = send(t, conn, request)
			if resp.StatusCode != http.StatusForbidden || body == "" || e.up.count() != 1 {
				t.Errorf("the next request: %d %q", resp.StatusCode, body)
			}
			if s := e.ended(gateway.ProtocolHTTP); s.Code != "" {
				t.Errorf("first %+v", s)
			}
			if s := e.ended(gateway.ProtocolHTTP); s.Code != "now_refused" {
				t.Errorf("second %+v", s)
			}
		})
	}
}

func TestSentUpstream(t *testing.T) {
	t.Parallel()
	// redecided returns what the re-decision of the flow was told.
	watch := func(e *env, v gateway.Verdict) (first, again chan gateway.Operation) {
		first, again = make(chan gateway.Operation, 10), make(chan gateway.Operation, 10)
		e.decider.Set(func(_ context.Context, op gateway.Operation, isFirst bool) (gateway.Verdict, error) {
			if isFirst {
				first <- op
			} else {
				again <- op
			}
			return v, nil
		})
		return first, again
	}
	t.Run("sent", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		first, again := watch(e, gateway.Verdict{Allow: true})
		openStream(t, e.client("alice"), e.server.PlainURL("/stream"))
		e.gateway.Invalidate()
		if op := <-first; op.SentUpstream {
			t.Error("a first decision says sent")
		}
		if op := <-again; !op.SentUpstream {
			t.Error("the re-decision of a stream says not sent")
		}
		e.up.release <- struct{}{}
	})
	t.Run("not yet sent", func(t *testing.T) {
		t.Parallel()
		atAttach, release := make(chan struct{}), make(chan struct{})
		e := newEnv(t, gateway.WithCredentials(attaching(func(context.Context, string, string, *http.Request) (func(int), error) {
			close(atAttach)
			<-release
			return func(int) {}, nil
		})))
		_, again := watch(e, gateway.Verdict{Allow: true, Credential: "c"})
		done := make(chan struct{})
		c := e.client("alice")
		req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, e.server.PlainURL("/x"), nil)
		if err != nil {
			t.Fatal(err)
		}
		go func() {
			defer close(done)
			if resp, err := c.Do(req); err == nil {
				_ = resp.Body.Close()
			}
		}()
		<-atAttach
		e.gateway.Invalidate()
		if op := <-again; op.SentUpstream || e.up.count() != 0 {
			t.Error("says sent while the credential is being attached")
		}
		close(release)
		<-done
	})
	t.Run("tunnel", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t, gateway.WithTLSMode(gateway.TLSSelective))
		_, again := watch(e, gateway.Verdict{Allow: true, Passthrough: true})
		if _, reply := e.connect("alice", e.server.TLSAddr()); reply.StatusCode != http.StatusOK {
			t.Fatalf("CONNECT: %d", reply.StatusCode)
		}
		e.gateway.Invalidate()
		if op := <-again; !op.SentUpstream {
			t.Error("an open tunnel says not sent")
		}
	})
}
