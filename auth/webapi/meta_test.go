package webapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/audit"
)

const (
	metaRemoteIP = "192.0.2.1" // httptest's RemoteAddr
	metaAgent    = "agent/1"
)

// wantMeta is what a chain makes of the metadata set earlier.
func wantMeta(earlier audit.Meta) audit.Meta {
	if !earlier.IP.IsValid() {
		earlier.IP = netip.MustParseAddr(metaRemoteIP)
	}
	if earlier.UserAgent == "" {
		earlier.UserAgent = metaAgent
	}
	if earlier.Via == "" {
		earlier.Via = "http"
	}
	return earlier
}

var metaCases = []struct {
	name    string
	earlier audit.Meta
}{
	{"nothing", audit.Meta{}},
	{"request ID", audit.Meta{RequestID: "req-1"}},
	{"correlation ID", audit.Meta{CorrelationID: "trace-1"}},
	{"address", audit.Meta{IP: netip.MustParseAddr("198.51.100.7")}},
	{"user agent", audit.Meta{UserAgent: "tool/2"}},
	{"channel", audit.Meta{Via: "mcp"}},
	{"everything", audit.Meta{
		RequestID: "req-1", CorrelationID: "trace-1", IP: netip.MustParseAddr("198.51.100.7"),
		UserAgent: "tool/2", Via: "mcp",
	}},
}

// metaRequest is a request whose context already carries earlier.
func metaRequest(ctx context.Context, earlier audit.Meta, method, url, body string) *http.Request {
	if !earlier.IsZero() {
		ctx = audit.WithMeta(ctx, earlier)
	}
	req := httptest.NewRequestWithContext(ctx, method, url, strings.NewReader(body))
	req.Header.Set("User-Agent", metaAgent)
	return req
}

func TestAuditMetaOnRequestContext(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	e.addUser("alice", "member")
	browser := e.newClient()
	raw, _ := issueToken(browser, "alice")
	cookie := "session=" + browser.cookieValue("session")
	paths := []struct {
		name           string
		chain          func(http.Handler) http.Handler
		cookie, bearer string
	}{
		{"browser session", e.api.Browser(), cookie, ""},
		{"browser anonymous", e.api.Browser(), "", ""},
		{"bearer token", e.api.Bearer(), "", raw},
		{"bearer anonymous", e.api.Bearer(), "", ""},
		{"authenticate session", e.api.Authenticate(), cookie, ""},
		{"authenticate token", e.api.Authenticate(), "", raw},
		{"session stream", func(h http.Handler) http.Handler { return e.api.Browser()(e.api.EndWithSession()(h)) }, cookie, ""},
		{"token stream", func(h http.Handler) http.Handler { return e.api.Bearer()(e.api.EndWithSession()(h)) }, "", raw},
	}
	for _, p := range paths {
		for _, tt := range metaCases {
			t.Run(p.name+"/"+tt.name, func(t *testing.T) {
				t.Parallel()
				var got audit.Meta
				h := p.chain(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) { got = audit.MetaFrom(r.Context()) }))
				req := metaRequest(t.Context(), tt.earlier, http.MethodGet, "/x", "")
				if p.cookie != "" {
					req.Header.Set("Cookie", p.cookie)
				}
				if p.bearer != "" {
					req.Header.Set("Authorization", "Bearer "+p.bearer)
				}
				h.ServeHTTP(httptest.NewRecorder(), req)
				if want := wantMeta(tt.earlier); got != want {
					t.Errorf("meta = %+v, want %+v", got, want)
				}
			})
		}
	}
}

// The events the API records itself, from a handler and from the session
// middleware's refusals.
func TestAuditMetaOfOwnEvents(t *testing.T) {
	t.Parallel()
	login := `{"username":"alice","password":"` + goodPassword + `"}`
	events := []struct {
		name, origin, action string
		status               int
	}{
		{"sign-in", "", "login", http.StatusOK},
		{"blocked request", "https://evil.example", "request.blocked", http.StatusForbidden},
	}
	for _, ev := range events {
		for _, tt := range metaCases {
			t.Run(ev.name+"/"+tt.name, func(t *testing.T) {
				t.Parallel()
				e := newEnv(t, nil)
				alice := e.addUser("alice", "member")
				req := metaRequest(t.Context(), tt.earlier, http.MethodPost, e.srv.URL+"/auth/login", login)
				req.Header.Set("Content-Type", "application/json")
				origin := ev.origin
				if origin == "" {
					origin = e.srv.URL
				}
				req.Header.Set("Origin", origin)
				rec := httptest.NewRecorder()
				e.api.Handler().ServeHTTP(rec, req)
				if rec.Code != ev.status {
					t.Fatalf("got %d %s", rec.Code, rec.Body)
				}
				got := e.sink.Events()
				if len(got) != 1 || got[0].Action != ev.action {
					t.Fatalf("events: %+v", got)
				}
				if want := wantMeta(tt.earlier); got[0].Meta != want {
					t.Errorf("meta = %+v, want %+v", got[0].Meta, want)
				}
				// An earlier address is for the audit record only.
				sessions, err := e.sessions.List(t.Context(), alice.ID)
				if err != nil {
					t.Fatal(err)
				}
				for _, s := range sessions {
					if s.IP != metaRemoteIP {
						t.Errorf("session IP = %q, want %q", s.IP, metaRemoteIP)
					}
				}
			})
		}
	}
}
