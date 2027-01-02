//nolint:bodyclose // the helpers read and close the bodies
package gateway_test

import (
	"context"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
)

// The checks of who may use an endpoint.
func TestEndpointIdentityChecks(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name   string
		auth   func(e *env) (gateway.Identity, error)
		status int
		code   string
	}{
		{"an identity without an ID", func(*env) (gateway.Identity, error) {
			return gateway.Identity{Tenant: "blue"}, nil
		}, http.StatusUnauthorized, "unauthenticated"},
		{"an expired identity", func(*env) (gateway.Identity, error) {
			return gateway.Identity{ID: "alice", ExpiresAt: time.Now().Add(-time.Second)}, nil
		}, http.StatusUnauthorized, "unauthenticated"},
		{"disconnected while being identified", func(e *env) (gateway.Identity, error) {
			e.gateway.Disconnect("alice")
			return e.identity["alice"], nil
		}, http.StatusForbidden, "disconnected"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			s := serveEndpoints(t, e, false, gateway.EndpointConfig{
				Endpoints: []gateway.Endpoint{e.endpoint("api", "")},
				Authenticator: gateway.AuthenticatorFunc(func(context.Context, *http.Request) (gateway.Identity, error) {
					return c.auth(e)
				}),
				IdentityHeaders: []string{"Authorization"},
			})
			resp, body := s.get(t, "/api/x")
			wantRefusal(t, resp, body, c.status, c.code)
			if e.up.count() != 0 || len(e.decider.Calls()) != 0 {
				t.Errorf("%d upstream, %d decisions", e.up.count(), len(e.decider.Calls()))
			}
		})
	}
}

func TestShutdownRefusesEndpointRequests(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := api(t, e)
	if err := e.gateway.Shutdown(t.Context()); err != nil {
		t.Fatal(err)
	}
	resp, body := s.get(t, "/api/x")
	wantRefusal(t, resp, body, http.StatusServiceUnavailable, "shutting_down")
	if e.up.count() != 0 || len(e.decider.Calls()) != 0 {
		t.Errorf("%d upstream", e.up.count())
	}
}

// The Authenticator sees nothing that goes upstream.
func TestTheAuthenticatorGetsNoBodyAndNoTrailers(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	seen := make(chan string, 1)
	s := serveEndpoints(t, e, false, gateway.EndpointConfig{
		Endpoints: []gateway.Endpoint{e.endpoint("api", "")},
		Authenticator: gateway.AuthenticatorFunc(func(ctx context.Context, r *http.Request) (gateway.Identity, error) {
			body, err := io.ReadAll(r.Body)
			if err != nil || len(body) != 0 || r.ContentLength != 0 || r.Trailer != nil || r.TransferEncoding != nil || r.GetBody != nil {
				seen <- "body " + string(body)
			} else {
				seen <- ""
			}
			return bearer(e).Authenticate(ctx, r)
		}),
		IdentityHeaders: []string{"Authorization"},
	})
	resp, _, _ := raw(t, s.server.Listener.Addr().String(), "POST /api/x HTTP/1.1\r\nHost: g\r\nAuthorization: Bearer alice\r\n"+
		"Transfer-Encoding: chunked\r\nTrailer: X-Sum\r\n\r\n4\r\nbody\r\n0\r\nX-Sum: 1\r\n\r\n")
	if got := <-seen; got != "" {
		t.Errorf("the Authenticator saw %q", got)
	}
	if _, body := e.up.last(t); resp.StatusCode != http.StatusOK || body != "body" {
		t.Errorf("%d, upstream got %q", resp.StatusCode, body)
	}
}

// What is removed from the headers of an endpoint's response does not come back
// as a trailer.
func TestEndpointDropsRewrittenHeadersFromTrailers(t *testing.T) {
	t.Parallel()
	dropped := []string{"Location", "Content-Location", "Refresh", "Strict-Transport-Security", "Clear-Site-Data", "Set-Cookie"}
	for name, declared := range map[string]bool{"declared": true, "not declared": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.up.respond = func(w http.ResponseWriter, _ *http.Request) {
				h := w.Header()
				prefix := http.TrailerPrefix
				if declared {
					prefix = ""
					h.Set("Trailer", strings.Join(dropped, ", ")+", X-Sum")
				}
				_, _ = io.WriteString(w, "ok")
				_ = http.NewResponseController(w).Flush()
				for _, n := range append(slices.Clone(dropped), "X-Sum") {
					h.Set(prefix+n, "https://evil.example/")
				}
			}
			resp, _ := api(t, e).get(t, "/api/x")
			if resp.Trailer.Get("X-Sum") == "" {
				t.Fatalf("no trailers: %v", resp.Trailer)
			}
			for _, n := range dropped {
				if resp.Trailer.Get(n) != "" {
					t.Errorf("trailer %s passed", n)
				}
			}
		})
	}
}

func TestChangingPlaintextOrCookiesCutsTheFlows(t *testing.T) {
	t.Parallel()
	changes := map[string]func(e *gateway.Endpoint){
		"plaintext": func(e *gateway.Endpoint) { e.Plaintext = false },
		"cookies":   func(e *gateway.Endpoint) { e.Cookies = true },
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			s := api(t, e)
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, s.server.URL+"/api/stream", nil)
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Authorization", "Bearer alice")
			resp, err := s.client(t).Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = resp.Body.Close() }()
			if _, err := io.ReadFull(resp.Body, make([]byte, len("first\n"))); err != nil {
				t.Fatal(err)
			}
			next := e.endpoint("api", "")
			change(&next)
			if err := s.handler.SetEndpoints([]gateway.Endpoint{next}); err != nil {
				t.Fatal(err)
			}
			brokenOff(t, resp.Body)
			if got := e.ended(gateway.ProtocolHTTP); got.Code != "cut" {
				t.Errorf("summary %+v", got)
			}
			if e.up.count() != 1 {
				t.Errorf("%d requests", e.up.count())
			}
		})
	}
}

// A WebSocket cannot carry out a limit, so a re-decision that adds one cuts it.
func TestAResponseLimitAddedToAWebSocketCutsIt(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.up.respond = switching("websocket")
	s := e.dialSocket("proxy", "")
	if s.resp.StatusCode != http.StatusSwitchingProtocols {
		t.Fatalf("%d", s.resp.StatusCode)
	}
	s.line(t, "hello")
	// The largest limit there is: it lowers nothing, and still cannot be
	// carried out.
	e.decider.Set(allow(gateway.Verdict{Allow: true, Upgrade: true, MaxResponse: math.MaxInt64}))
	e.gateway.Invalidate()
	eventually(t, "the re-decision", func() bool { return e.gateway.Stats().Pending == 0 })
	s.ends(t)
	if got := e.ended(gateway.ProtocolWebSocket); got.Code != "revoked" {
		t.Errorf("summary %+v", got)
	}
}

// A Decider that keeps and changes the maps it answered with does not change
// what a flow runs under, which a re-decision is compared with.
func TestTransformsAreCopiedFromTheVerdict(t *testing.T) {
	t.Parallel()
	// Each call makes its own map and slice, which the Decider then changes.
	cases := map[string]func() (gateway.HeaderTransform, func()){
		"set": func() (gateway.HeaderTransform, func()) {
			set := map[string]string{"X-A": "1"}
			return gateway.HeaderTransform{Set: set}, func() { set["X-A"] = "2" }
		},
		"remove": func() (gateway.HeaderTransform, func()) {
			remove := []string{"X-B"}
			return gateway.HeaderTransform{Remove: remove}, func() { remove[0] = "X-C" }
		},
	}
	for name, build := range cases {
		for _, side := range []string{"request", "response"} {
			t.Run(name+" "+side, func(t *testing.T) {
				t.Parallel()
				transform, change := build()
				v := gateway.Verdict{Allow: true, RequestHeaders: transform}
				if side == "response" {
					v = gateway.Verdict{Allow: true, ResponseHeaders: transform}
				}
				e := newEnv(t)
				e.decider.Set(func(_ context.Context, _ gateway.Operation, first bool) (gateway.Verdict, error) {
					if !first {
						change()
					}
					return v, nil
				})
				// Plain, so that there is one flow to decide again. The
				// client's limit ends the test when the flow is not cut.
				c := e.client("alice")
				c.Timeout = 20 * time.Second
				body := openStream(t, c, e.server.PlainURL("/stream"))
				e.gateway.Invalidate()
				brokenOff(t, body)
			})
		}
	}
}

func TestControlCharactersInValuesAreRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := api(t, e)
	for _, value := range []string{"a\x00", "\x01", "a\x08b", "\x0b", "\x1b[0m", "a\x1f", "a\x7f"} {
		tr := gateway.HeaderTransform{Set: map[string]string{"X-A": value}}
		for _, v := range []gateway.Verdict{{Allow: true, RequestHeaders: tr}, {Allow: true, ResponseHeaders: tr}} {
			e.decider.Set(allow(v))
			resp, body := s.get(t, "/api/x")
			wantRefusal(t, resp, body, http.StatusForbidden, "transform_refused")
		}
	}
	if e.up.count() != 0 {
		t.Errorf("%d requests reached the upstream", e.up.count())
	}
}

// cutAfterWrite cuts every flow once a part of the body has been flushed to the
// client.
type cutAfterWrite struct {
	http.ResponseWriter
	wrote bool
	cut   func()
}

func (w *cutAfterWrite) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func (w *cutAfterWrite) Write(p []byte) (int, error) {
	w.wrote = true
	return w.ResponseWriter.Write(p)
}

func (w *cutAfterWrite) FlushError() error {
	err := http.NewResponseController(w.ResponseWriter).Flush()
	if w.wrote {
		w.cut()
	}
	return err
}

// A cut that is there when the upstream's body ends is not lost while the end
// of the response is still to be marked. With a stated length the client has
// it all once the last byte is flushed, and nothing is left to cut.
func TestACutAtTheEndOfTheBody(t *testing.T) {
	t.Parallel()
	cases := map[string]struct {
		length       string
		code, action string
	}{
		"stated length": {length: "2", action: "gateway.end"},
		"no length":     {code: "cut", action: "gateway.cancel"},
	}
	for name, want := range cases {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.up.respond = func(w http.ResponseWriter, _ *http.Request) {
				if want.length != "" {
					w.Header().Set("Content-Length", want.length)
				}
				_, _ = io.WriteString(w, "ok")
				_ = http.NewResponseController(w).Flush()
			}
			s := serveEndpoints(t, e, false, gateway.EndpointConfig{
				Endpoints:       []gateway.Endpoint{{Name: "api", Upstream: "http://" + e.server.Addr(), Plaintext: true}},
				Authenticator:   bearer(e),
				IdentityHeaders: []string{"Authorization"},
			})
			server := wrapped(t, s.handler, func(w http.ResponseWriter, r *http.Request, next http.Handler) {
				next.ServeHTTP(&cutAfterWrite{ResponseWriter: w, cut: func() {
					e.gateway.CutWhere(func(gateway.Flow) bool { return true })
				}}, r)
			})
			conn, err := new(net.Dialer).DialContext(t.Context(), "tcp", server.Listener.Addr().String())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = conn.Close() }()
			if _, err := io.WriteString(conn, "GET /api/x HTTP/1.1\r\nHost: g\r\nAuthorization: Bearer alice\r\n\r\n"); err != nil {
				t.Fatal(err)
			}
			resp := readResponse(t, conn)
			body, err := io.ReadAll(resp.Body)
			if complete := err == nil && string(body) == "ok"; complete != (want.code == "") {
				t.Errorf("the client read %q, %v", body, err)
			}
			if got := e.next(); got.Code != want.code {
				t.Errorf("summary %+v", got)
			}
			events := e.audit.Events()
			if len(events) != 2 || events[1].Action != want.action {
				t.Errorf("events %+v", events)
			}
		})
	}
}

// The end record says which headers the Verdict changes, without their values,
// and which limit applied.
func TestTheEndRecordNamesTransformsAndLimit(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.decider.Set(allow(gateway.Verdict{
		Allow:           true,
		RequestHeaders:  gateway.HeaderTransform{Set: map[string]string{"x-b": "secret-value", "X-A": "v"}, Remove: []string{"X-C", "x-a"}},
		ResponseHeaders: gateway.HeaderTransform{Remove: []string{"x-internal"}},
		MaxResponse:     100,
	}))
	api(t, e).get(t, "/api/x")
	e.next()
	events := e.audit.Events()
	end := events[len(events)-1]
	if !slices.Equal(names(end.Details["request_headers"]), []string{"X-A", "X-B", "X-C"}) ||
		!slices.Equal(names(end.Details["response_headers"]), []string{"X-Internal"}) ||
		end.Details["max_response"] == nil {
		t.Errorf("details %v", end.Details)
	}
	if text := fmt.Sprint(events); strings.Contains(text, "secret-value") {
		t.Errorf("a value was recorded: %s", text)
	}

	// Nothing is added for a Verdict without them.
	e.decider.Set(allow(gateway.Verdict{Allow: true}))
	api(t, e).get(t, "/api/x")
	e.next()
	events = e.audit.Events()
	for _, key := range []string{"request_headers", "response_headers", "max_response"} {
		if v, found := events[len(events)-1].Details[key]; found {
			t.Errorf("%s: %v", key, v)
		}
	}
}

func names(v any) []string {
	switch v := v.(type) {
	case []string:
		return v
	case []any:
		var s []string
		for _, n := range v {
			s = append(s, fmt.Sprint(n))
		}
		return s
	}
	return nil
}
