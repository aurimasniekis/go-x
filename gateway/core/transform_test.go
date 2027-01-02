//nolint:bodyclose // the helpers read and close the bodies
package gateway_test

import (
	"context"
	"io"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
)

func TestTransformsChangeHeadersOnly(t *testing.T) {
	t.Parallel()
	var attachSaw string
	seen := make(chan struct{})
	e := newEnv(t, gateway.WithCredentials(attaching(func(_ context.Context, _, _ string, out *http.Request) (func(int), error) {
		attachSaw = out.Header.Get("X-Added") + "," + out.Header.Get("X-Drop")
		out.Header.Set("Authorization", "Bearer s3cret")
		close(seen)
		return func(int) {}, nil
	})))
	e.decider.Set(allow(gateway.Verdict{
		Allow: true, Credential: "c",
		RequestHeaders: gateway.HeaderTransform{
			Set:    map[string]string{"X-Added": "policy", "X_Replaced": "policy"},
			Remove: []string{"x-drop", "User-Agent"},
		},
		ResponseHeaders: gateway.HeaderTransform{
			Set:    map[string]string{"X-Frame-Options": "DENY"},
			Remove: []string{"x_internal", "Content-Type", "Date", "X-Sum"},
		},
	}))
	e.up.respond = func(w http.ResponseWriter, _ *http.Request) {
		h := w.Header()
		h.Set("X-Internal", "x")
		h.Set("X-Frame-Options", "ALLOW")
		h.Set("Content-Type", "text/plain")
		h.Set("Trailer", "X-Sum, X-Other")
		_, _ = io.WriteString(w, "<html>body</html>")
		_ = http.NewResponseController(w).Flush()
		h.Set("X-Sum", "1")
		h.Set("X-Other", "2")
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, e.server.URL("/x"), strings.NewReader("sent as it is"))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Replaced", "client")
	req.Header.Set("X-Drop", "client")
	resp, body := roundTrip(t, e.client("alice"), req)
	<-seen
	got, sent := e.up.last(t)
	if attachSaw != "policy," {
		t.Errorf("Attach saw %q", attachSaw)
	}
	if got.Header.Get("X-Added") != "policy" || got.Header.Get("X_replaced") != "policy" || got.Header.Get("X-Replaced") != "" ||
		got.Header.Get("X-Drop") != "" || got.Header.Get("User-Agent") != "" || sent != "sent as it is" {
		t.Errorf("upstream got %v %q", got.Header, sent)
	}
	if body != "<html>body</html>" || resp.Header.Get("X-Frame-Options") != "DENY" {
		t.Errorf("response %v %q", resp.Header, body)
	}
	for _, name := range []string{"X-Internal", "Content-Type", "Date"} {
		if resp.Header.Get(name) != "" {
			t.Errorf("%s reached the client", name)
		}
	}
	if resp.Trailer.Get("X-Sum") != "" || resp.Trailer.Get("X-Other") != "2" {
		t.Errorf("trailers %v", resp.Trailer)
	}
	for name, values := range resp.Header {
		if slices.ContainsFunc(values, func(v string) bool { return strings.Contains(v, "s3cret") }) {
			t.Errorf("the credential is in %s", name)
		}
	}
}

func TestTransformsThatAreRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t, gateway.WithCredentialHeaders("X-Own-Key"))
	names := []string{
		"Connection", "Keep-Alive", "Proxy-Connection", "Proxy-Authenticate", "Proxy-Authorization", "Proxy-Anything", "TE",
		"Trailer", "Transfer-Encoding", "Upgrade", "HTTP2-Settings", "Content-Length", "Content-Encoding", "Content-Range",
		"Expect", "Sec-WebSocket-Key", "Host", "Authorization", "Cookie", "Set-Cookie", "set_cookie", "X-Api-Key", "X-Own-Key",
		"Authentication-Info", "Forwarded", "X-Forwarded-For", "x_forwarded_host", "X-Real-IP", "Via", "X-HTTP-Method-Override",
		"X-Original-URL", "X-Original-URI", "X-Original-Method", "X-Original-Host", "X-HTTP-Path-Override", "X-Host",
		"X-HTTP-Method", "X-Method-Override", "X-Rewrite-URL", "Cookie2", "Set-Cookie2", "Api-Key", "X-Auth-Token",
		"Private-Token", "X-Goog-Api-Key", "Alt-Svc", "bad name", "",
	}
	var transforms []gateway.HeaderTransform
	for _, n := range names {
		transforms = append(transforms,
			gateway.HeaderTransform{Set: map[string]string{n: "v"}},
			gateway.HeaderTransform{Remove: []string{n}})
	}
	transforms = append(transforms,
		gateway.HeaderTransform{Set: map[string]string{"X-A": "line\r\nX-B: 1"}},
		gateway.HeaderTransform{Set: map[string]string{"X-A": "1", "x_a": "2"}})
	s := api(t, e)
	for _, tr := range transforms {
		for _, v := range []gateway.Verdict{{Allow: true, RequestHeaders: tr}, {Allow: true, ResponseHeaders: tr}} {
			e.decider.Set(allow(v))
			resp, body := s.get(t, "/api/x")
			if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "transform_refused") {
				t.Errorf("%+v: %d %s", tr, resp.StatusCode, body)
			}
			e.next()
		}
	}
	if n := e.up.count(); n != 0 {
		t.Errorf("%d requests reached the upstream", n)
	}
}

// On an endpoint no transform decides where the client goes.
func TestEndpointRefusesTransformsOfItsOwnHeaders(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	s := api(t, e)
	for _, name := range []string{"Location", "content_location", "Refresh"} {
		for _, tr := range []gateway.HeaderTransform{{Set: map[string]string{name: "/x"}}, {Remove: []string{name}}} {
			e.decider.Set(allow(gateway.Verdict{Allow: true, ResponseHeaders: tr}))
			resp, body := s.get(t, "/api/x")
			if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "transform_refused") {
				t.Errorf("%+v: %d %s", tr, resp.StatusCode, body)
			}
			// The proxy has no such rules.
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, e.server.URL("/x"), nil)
			if err != nil {
				t.Fatal(err)
			}
			before := e.up.count()
			if resp, _ := roundTrip(t, e.client("alice"), req); resp.StatusCode != http.StatusOK || e.up.count() != before+1 {
				t.Errorf("%+v through the proxy: %d", tr, resp.StatusCode)
			}
		}
	}
	// What the endpoint removes, a transform cannot bring back.
	e.decider.Set(allow(gateway.Verdict{Allow: true, ResponseHeaders: gateway.HeaderTransform{
		Set: map[string]string{"Strict-Transport-Security": "max-age=1"},
	}}))
	if resp, _ := s.get(t, "/api/x"); resp.StatusCode != http.StatusOK || resp.Header.Get("Strict-Transport-Security") != "" {
		t.Errorf("%d %v", resp.StatusCode, resp.Header)
	}
}

func TestTransformsOfAnUpgrade(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.up.respond = switching("websocket")
	e.decider.Set(allow(gateway.Verdict{
		Allow: true, Upgrade: true,
		RequestHeaders:  gateway.HeaderTransform{Set: map[string]string{"X-Added": "policy"}},
		ResponseHeaders: gateway.HeaderTransform{Set: map[string]string{"X-Policy": "yes"}, Remove: []string{"X-Seen"}},
	}))
	s := e.dialSocket("proxy", "")
	got, _ := e.up.last(t)
	if s.resp.StatusCode != http.StatusSwitchingProtocols || got.Header.Get("X-Added") != "policy" ||
		s.resp.Header.Get("X-Policy") != "yes" || s.resp.Header.Get("X-Seen") != "" || s.resp.Header.Get("Upgrade") != "websocket" {
		t.Errorf("%d %v", s.resp.StatusCode, s.resp.Header)
	}
}

func TestOtherTransformsCutTheFlow(t *testing.T) {
	t.Parallel()
	first := gateway.Verdict{
		Allow:           true,
		RequestHeaders:  gateway.HeaderTransform{Set: map[string]string{"X-A": "1"}, Remove: []string{"X-B", "X-C"}},
		ResponseHeaders: gateway.HeaderTransform{Remove: []string{"X-D"}},
	}
	change := func(f func(v *gateway.Verdict)) gateway.Verdict {
		v := first
		f(&v)
		return v
	}
	cases := []struct {
		name string
		next gateway.Verdict
		cut  bool
	}{
		{"the same, otherwise written", change(func(v *gateway.Verdict) {
			v.RequestHeaders = gateway.HeaderTransform{Set: map[string]string{"x_a": "1"}, Remove: []string{"x-c", "X-B", "x-b"}}
		}), false},
		{"another value", change(func(v *gateway.Verdict) { v.RequestHeaders.Set = map[string]string{"X-A": "2"} }), true},
		{"fewer removed", change(func(v *gateway.Verdict) { v.RequestHeaders.Remove = []string{"X-B"} }), true},
		{"no response transform", change(func(v *gateway.Verdict) { v.ResponseHeaders = gateway.HeaderTransform{} }), true},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.decider.Set(allow(first))
			body := openStream(t, e.client("alice"), e.server.URL("/stream"))
			e.decider.Set(allow(c.next))
			e.gateway.Invalidate()
			if c.cut {
				brokenOff(t, body)
			} else {
				eventually(t, "the re-decision", func() bool { return e.gateway.Stats().Pending == 0 })
				e.up.release <- struct{}{}
				if rest, err := io.ReadAll(body); err != nil || string(rest) != "last\n" {
					t.Errorf("%q, %v", rest, err)
				}
			}
			if e.up.count() != 1 {
				t.Errorf("%d requests", e.up.count())
			}
		})
	}
}

// A tunnel cannot carry out a transform or a limit; an inspected connection
// leaves them to its requests.
func TestTransformsAndLimitsNeedInspection(t *testing.T) {
	t.Parallel()
	verdicts := map[string]gateway.Verdict{
		"request":  {Allow: true, Passthrough: true, RequestHeaders: gateway.HeaderTransform{Remove: []string{"X-A"}}},
		"response": {Allow: true, Passthrough: true, ResponseHeaders: gateway.HeaderTransform{Remove: []string{"X-A"}}},
		"limit":    {Allow: true, Passthrough: true, MaxResponse: 10},
		"no body":  {Allow: true, Passthrough: true, MaxResponse: -1},
	}
	for name, v := range verdicts {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, gateway.WithTLSMode(gateway.TLSSelective))
			e.decider.Set(allow(v))
			if _, reply := e.connect("alice", e.server.TLSAddr()); reply.StatusCode != http.StatusForbidden {
				t.Errorf("tunnel: %d", reply.StatusCode)
			}
			// Inspected, the CONNECT itself carries none of it.
			inspected := newEnv(t)
			inspected.decider.Set(allow(v))
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, inspected.server.URL("/x"), nil)
			if err != nil {
				t.Fatal(err)
			}
			c := inspected.client("alice")
			c.Timeout = 20 * time.Second
			status := http.StatusOK
			if v.MaxResponse < 0 {
				status = http.StatusBadGateway // "ok" is a body
			}
			if resp, _ := roundTrip(t, c, req); resp.StatusCode != status || inspected.up.count() != 1 || e.up.count() != 0 {
				t.Errorf("inspected: %d", resp.StatusCode)
			}
		})
	}
}
