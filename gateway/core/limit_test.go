//nolint:bodyclose // the helpers read and close the bodies
package gateway_test

import (
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
)

// sized answers "/<status>/<length>" with that many bytes; "?stream" leaves
// the length out.
func sized(w http.ResponseWriter, r *http.Request) {
	parts := strings.Split(strings.Trim(r.URL.Path, "/"), "/")
	status, _ := strconv.Atoi(parts[0])
	n, _ := strconv.Atoi(parts[1])
	if r.URL.RawQuery != "stream" {
		w.Header().Set("Content-Length", strconv.Itoa(n))
	}
	w.WriteHeader(status)
	if r.URL.RawQuery == "stream" {
		_ = http.NewResponseController(w).Flush()
	}
	_, _ = io.WriteString(w, strings.Repeat("x", n))
}

func TestResponseLimit(t *testing.T) {
	t.Parallel()
	const refused, cut = "refused", "cut"
	cases := []struct {
		name, method, path string
		max                int64
		want               string // refused, cut or the body
	}{
		{"known, over", "GET", "/200/11", 10, refused},
		{"known, at it", "GET", "/200/10", 10, "xxxxxxxxxx"},
		{"unknown, over", "GET", "/200/11?stream", 10, cut},
		{"unknown, at it", "GET", "/200/10?stream", 10, "xxxxxxxxxx"},
		{"no limit", "GET", "/200/11", 0, "xxxxxxxxxxx"},
		{"no body allowed", "GET", "/200/1", -1, refused},
		{"no body allowed, unknown", "GET", "/200/1?stream", -1, cut},
		{"no body allowed, empty", "GET", "/200/0", -1, ""},
		{"HEAD", "HEAD", "/200/11", 10, ""},
		{"204", "GET", "/204/0", -1, ""},
		{"304 with a length", "GET", "/304/11", 10, ""},
		{"an error status", "GET", "/500/11", 10, refused},
	}
	for _, inspected := range []bool{false, true} {
		for _, c := range cases {
			t.Run(c.name+" inspected="+strconv.FormatBool(inspected), func(t *testing.T) {
				t.Parallel()
				e := newEnv(t)
				e.up.respond = sized
				e.decider.Set(allow(gateway.Verdict{Allow: true, MaxResponse: c.max}))
				url := e.server.PlainURL(c.path)
				if inspected {
					url = e.server.URL(c.path)
				}
				req, err := http.NewRequestWithContext(t.Context(), c.method, url, nil)
				if err != nil {
					t.Fatal(err)
				}
				resp, err := e.client("alice").Do(req)
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = resp.Body.Close() }()
				body, err := io.ReadAll(resp.Body)
				s := e.ended(gateway.ProtocolHTTP)
				switch c.want {
				case refused:
					if resp.StatusCode != http.StatusBadGateway || !strings.Contains(string(body), "response_too_large") ||
						s.Code != "response_too_large" || s.Received != 0 {
						t.Errorf("%d %q, summary %+v", resp.StatusCode, body, s)
					}
				case cut:
					if err == nil || int64(len(body)) > max(c.max, 0) || s.Code != "response_too_large" {
						t.Errorf("%q, %v, summary %+v", body, err, s)
					}
				default:
					// Go's HTTP/2 client expects a body after a 304
					// that states a length, whoever sends it.
					if err != nil && resp.StatusCode != http.StatusNotModified || string(body) != c.want || s.Code != "" {
						t.Errorf("%d %q, %v, summary %+v", resp.StatusCode, body, err, s)
					}
				}
				if e.up.count() != 1 {
					t.Errorf("%d requests", e.up.count())
				}
				events := e.audit.Events()
				if last := events[len(events)-1]; last.Reason != s.Code {
					t.Errorf("end record %+v", last)
				}
			})
		}
	}
}

// An HTTP/1.0 client takes the end of the connection for the end of a response
// without a length.
func TestResponseLimitAndHTTP10(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.up.respond = sized
	e.decider.Set(allow(gateway.Verdict{Allow: true, MaxResponse: 10}))
	for path, status := range map[string]int{"/200/1?stream": http.StatusBadGateway, "/200/1": http.StatusOK} {
		resp, body, _ := raw(t, e.proxy.Addr(), "GET http://"+e.server.Addr()+path+" HTTP/1.0\r\nProxy-Authorization: Basic YWxpY2U6YWxpY2U=\r\n\r\n")
		if resp.StatusCode != status {
			t.Errorf("%s: %d %s", path, resp.StatusCode, body)
		}
	}
}

func TestResponseLimitOnAnEndpoint(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.up.respond = sized
	e.decider.Set(allow(gateway.Verdict{Allow: true, MaxResponse: 10}))
	s := api(t, e)
	if resp, body := s.get(t, "/api/200/11"); resp.StatusCode != http.StatusBadGateway || e.up.count() != 1 {
		t.Errorf("%d %s", resp.StatusCode, body)
	}
}

func TestALowerResponseLimitCutsTheFlow(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		first, next int64
		cut         bool
	}{
		{"lower", 100, 99, true},
		{"set where none was", 0, 100, true},
		{"none allowed", 100, -1, true},
		{"the same", 100, 100, false},
		{"higher", 100, 101, false},
		{"lifted", 100, 0, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			e.decider.Set(allow(gateway.Verdict{Allow: true, MaxResponse: c.first}))
			body := openStream(t, e.client("alice"), e.server.URL("/stream"))
			e.decider.Set(allow(gateway.Verdict{Allow: true, MaxResponse: c.next}))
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

func TestAWebSocketCannotCarryAResponseLimit(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.up.respond = switching("websocket")
	verdict := gateway.Verdict{Allow: true, Upgrade: true, MaxResponse: 10}
	e.decider.Set(func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) { return verdict, nil })
	s := api(t, e)
	resp, body, _ := raw(t, s.server.Listener.Addr().String(), "GET /api/ws HTTP/1.1\r\nHost: g\r\nAuthorization: Bearer alice\r\nConnection: Upgrade\r\nUpgrade: websocket\r\n\r\n")
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, "upgrade_rules") || e.up.count() != 0 {
		t.Errorf("%d %s", resp.StatusCode, body)
	}
}
