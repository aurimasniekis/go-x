package webapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/rbac"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/auth/webapi/webapitest"
)

// faults makes the named store call fail, after letting some through.
type faults struct {
	mu    sync.Mutex
	armed map[string]*fault
}

type fault struct {
	skip int
	err  error
}

func (f *faults) arm(call string, skip int, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.armed == nil {
		f.armed = map[string]*fault{}
	}
	f.armed[call] = &fault{skip: skip, err: err}
}

func (f *faults) hit(call string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	v := f.armed[call]
	switch {
	case v == nil:
		return nil
	case v.skip > 0:
		v.skip--
		return nil
	}
	return v.err
}

type brokenUsers struct {
	*webapitest.MemoryStore
	f *faults
}

func (s brokenUsers) UserByID(ctx context.Context, id string) (webapi.User, error) {
	if err := s.f.hit("UserByID"); err != nil {
		return webapi.User{}, err
	}
	return s.MemoryStore.UserByID(ctx, id)
}

func (s brokenUsers) UserByIdentity(ctx context.Context, iss, sub string) (webapi.User, error) {
	if err := s.f.hit("UserByIdentity"); err != nil {
		return webapi.User{}, err
	}
	return s.MemoryStore.UserByIdentity(ctx, iss, sub)
}

func (s brokenUsers) CreateFederated(ctx context.Context, c oidc.Claims) (webapi.User, error) {
	if err := s.f.hit("CreateFederated"); err != nil {
		return webapi.User{}, err
	}
	return s.MemoryStore.CreateFederated(ctx, c)
}

func (s brokenUsers) Identities(ctx context.Context, id string) ([]webapi.Identity, error) {
	if err := s.f.hit("Identities"); err != nil {
		return nil, err
	}
	return s.MemoryStore.Identities(ctx, id)
}

// LinkIdentity fails after the link is written, as a lost commit reply does.
func (s brokenUsers) LinkIdentity(ctx context.Context, id, iss, sub string) error {
	err := s.MemoryStore.LinkIdentity(ctx, id, iss, sub)
	if ferr := s.f.hit("LinkIdentity"); ferr != nil {
		return ferr
	}
	if ferr := s.f.hit("after link: UserByID"); ferr != nil {
		s.f.arm("UserByID", 0, ferr)
	}
	return err
}

func (s brokenUsers) UnlinkIdentity(ctx context.Context, id, iss, sub string) error {
	if err := s.f.hit("UnlinkIdentity"); err != nil {
		return err
	}
	return s.MemoryStore.UnlinkIdentity(ctx, id, iss, sub)
}

type brokenSessions struct {
	session.Store
	f *faults
}

func (s brokenSessions) Create(ctx context.Context, v session.Session, digest, csrf []byte) error {
	if err := s.f.hit("Create"); err != nil {
		return err
	}
	return s.Store.Create(ctx, v, digest, csrf)
}

func (s brokenSessions) ByDigest(ctx context.Context, digest []byte) (session.Session, []byte, error) {
	if err := s.f.hit("ByDigest"); err != nil {
		return session.Session{}, nil, err
	}
	return s.Store.ByDigest(ctx, digest)
}

type brokenGrants struct {
	*grants
	f *faults
}

func (g brokenGrants) LoadGrants(ctx context.Context) ([]rbac.Grant, error) {
	if err := g.f.hit("LoadGrants"); err != nil {
		return nil, err
	}
	return g.grants.LoadGrants(ctx)
}

// logRecords keeps every log record.
type logRecords struct {
	mu   sync.Mutex
	recs []slog.Record
}

func (*logRecords) Enabled(context.Context, slog.Level) bool { return true }
func (l *logRecords) WithAttrs([]slog.Attr) slog.Handler     { return l }
func (l *logRecords) WithGroup(string) slog.Handler          { return l }
func (l *logRecords) Handle(_ context.Context, r slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.recs = append(l.recs, r.Clone())
	return nil
}

// levels returns the levels of the records with an attribute that contains s.
func (l *logRecords) levels(s string) []slog.Level {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []slog.Level
	for i := range l.recs {
		l.recs[i].Attrs(func(a slog.Attr) bool {
			if !strings.Contains(a.Value.String(), s) {
				return true
			}
			out = append(out, l.recs[i].Level)
			return false
		})
	}
	return out
}

type brokenEnv struct {
	*ssoEnv
	f        *faults
	logs     *logRecords
	sessions brokenSessions
}

func newBrokenEnv(t *testing.T, jit *oidc.JITRules, extra ...webapi.Option) *brokenEnv {
	t.Helper()
	be := &brokenEnv{f: &faults{}, logs: &logRecords{}}
	opts := append([]webapi.Option{
		webapi.WithLogger(slog.New(be.logs)),
		webapi.WithSSOPaths("/", "/login"),
		webapi.WithSSOLinkPaths("", "/settings"),
		webapi.WithSSOReauthPaths("", "/confirm"),
	}, extra...)
	be.ssoEnv = newSSOEnvWith(t, newIDP(t), jit, func(e *env) {
		e.wrapUsers = func(webapi.UserStore) webapi.UserStore { return brokenUsers{e.users, be.f} }
		be.sessions = brokenSessions{session.NewMemoryStore(), be.f}
		var err error
		if e.sessions, err = session.NewManager(be.sessions, session.WithClock(e.now)); err != nil {
			t.Fatal(err)
		}
		policy := rbac.Policy{Roles: map[rbac.Role][]rbac.Permission{"member": {permRead}}, Order: []rbac.Role{"member"}}
		if e.rbac, err = rbac.New(t.Context(), policy, brokenGrants{e.grants, be.f}); err != nil {
			t.Fatal(err)
		}
	}, opts...)
	return be
}

// begin takes a new browser as far as the callback of flow and returns it,
// the callback's URL and the signed-in user's ID, empty for a sign-in.
func (be *brokenEnv) begin(flow string) (c *client, callback, userID string) {
	be.t.Helper()
	c = be.newClient()
	var target string
	switch flow {
	case "login":
		target = c.get("/auth/sso/idp/start").Header.Get("Location")
	case "reauth":
		be.flow(c, "/auth/sso/idp/start")
		userID = meUserID(be.t, c)
		target = c.get("/auth/sso/idp/start?reauth=1").Header.Get("Location")
	case "link":
		userID = be.addUser("alice", "member").ID
		c.login("alice")
		target = c.postEmpty("/auth/sso/idp/link").str("url")
	}
	return c, be.idp.Authorize(be.t.Context(), target).RequestURI(), userID
}

// state is how many live sessions and linked identities the user has.
func (be *brokenEnv) state(userID string) (sessions, identities int) {
	be.t.Helper()
	ss, err := be.sessions.List(be.t.Context(), userID)
	if err != nil {
		be.t.Fatal(err)
	}
	ids, err := be.users.Identities(be.t.Context(), userID)
	if err != nil {
		be.t.Fatal(err)
	}
	return len(ss), len(ids)
}

var failurePaths = map[string]string{"login": "/login", "reauth": "/confirm", "link": "/settings"}

var flowActions = map[string]string{"login": "login", "reauth": "session.reauth", "link": "identity.link"}

// onlyFailure returns the one failure among evs, and requires that action has
// no success.
func onlyFailure(t *testing.T, evs []audit.Event, action string) audit.Event {
	t.Helper()
	var failures []audit.Event
	for i := range evs {
		if evs[i].Outcome != audit.OutcomeSuccess {
			failures = append(failures, evs[i])
		} else if evs[i].Action == action {
			t.Errorf("%s audited as a success", action)
		}
	}
	if len(failures) != 1 {
		t.Fatalf("%d failures audited, want 1: %+v", len(failures), evs)
	}
	return failures[0]
}

// noSessionCookie requires that r set no session cookie.
func noSessionCookie(t *testing.T, r resp) {
	t.Helper()
	for _, v := range r.Header.Values("Set-Cookie") {
		if strings.HasPrefix(v, "session=") {
			t.Errorf("a session cookie was set: %q", v)
		}
	}
}

// Every error of a callback sends the browser to the failure path of its flow,
// with one audit event and the error in the log.
func TestSSOCallbackInternalErrors(t *testing.T) {
	t.Parallel()
	down := errInjected
	for _, tc := range []struct {
		name, flow string
		// step is what the log says failed.
		step string
		arm  func(f *faults)
		// lost is how many sessions of the user the failure ends, linked how
		// many identities stay.
		lost, linked int
		kept         bool
	}{
		{name: "identity lookup", flow: "login", step: "sso sign-in", arm: func(f *faults) { f.arm("UserByIdentity", 0, down) }},
		{name: "account creation", flow: "login", step: "sso sign-in", arm: func(f *faults) { f.arm("CreateFederated", 0, down) }},
		{name: "grants reload", flow: "login", step: "sso sign-in", arm: func(f *faults) { f.arm("LoadGrants", 0, down) }},
		{name: "session store", flow: "login", step: "create session", arm: func(f *faults) { f.arm("Create", 0, down) }},
		{name: "account check", flow: "login", step: "confirm account", arm: func(f *faults) { f.arm("UserByID", 0, down) }},
		{name: "identity check", flow: "login", step: "confirm account", arm: func(f *faults) { f.arm("UserByIdentity", 1, down) }},

		{name: "identity lookup", flow: "reauth", step: "load identity", linked: 1, arm: func(f *faults) { f.arm("UserByIdentity", 0, down) }},
		{name: "rotation", flow: "reauth", step: "rotate session", linked: 1, arm: func(f *faults) { f.arm("Create", 0, down) }},
		// The rotation revoked the old session, and the new one is discarded.
		{name: "account check", flow: "reauth", step: "confirm account", linked: 1, lost: 1, arm: func(f *faults) { f.arm("UserByID", 1, down) }},
		{name: "identity check", flow: "reauth", step: "confirm account", linked: 1, lost: 1, arm: func(f *faults) { f.arm("UserByIdentity", 1, down) }},

		{name: "session check", flow: "link", step: "validate session", arm: func(f *faults) { f.arm("ByDigest", 1, down) }},
		{name: "account check", flow: "link", step: "load user", arm: func(f *faults) { f.arm("UserByID", 1, down) }},
		{name: "identity list", flow: "link", step: "list identities", arm: func(f *faults) { f.arm("Identities", 0, down) }},
		{name: "link", flow: "link", step: "link identity", arm: func(f *faults) { f.arm("LinkIdentity", 0, down) }},
		{name: "second check", flow: "link", step: "load user", arm: func(f *faults) { f.arm("after link: UserByID", 0, down) }},
		{name: "second check and unlink", flow: "link", step: "load user", linked: 1, kept: true, arm: func(f *faults) {
			f.arm("after link: UserByID", 0, down)
			f.arm("UnlinkIdentity", 0, down)
		}},
	} {
		t.Run(tc.flow+"/"+tc.name, func(t *testing.T) {
			t.Parallel()
			be := newBrokenEnv(t, &oidc.JITRules{})
			c, callback, userID := be.begin(tc.flow)
			sessions, _ := be.state(userID)
			before := len(be.sink.Events())
			tc.arm(be.f)

			r := c.get(callback)
			if got, want := r.Header.Get("Location"), failurePaths[tc.flow]+"?sso_error=failed"; r.Status != http.StatusSeeOther || got != want {
				t.Fatalf("callback: %d %q %s, want 303 %q", r.Status, got, r.Raw, want)
			}
			noSessionCookie(t, r)

			ev := onlyFailure(t, be.sink.Events()[before:], flowActions[tc.flow])
			if ev.Action != flowActions[tc.flow] || ev.Outcome != audit.OutcomeFailure || ev.Reason != "internal_error" {
				t.Errorf("audit: %s %s %q", ev.Action, ev.Outcome, ev.Reason)
			}
			raw, err := json.Marshal(ev)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Contains(string(raw), "SECRET-DETAIL") {
				t.Errorf("the error is in the audit event: %s", raw)
			}
			if got := ev.Details["subject"]; (tc.flow == "login") != (got == "user-1") {
				t.Errorf("subject in the detail = %v", got)
			}
			if _, kept := ev.Details["link_kept"]; kept != tc.kept {
				t.Errorf("link_kept = %v, want %v", kept, tc.kept)
			}
			if got := be.logs.levels("SECRET-DETAIL"); !slices.Contains(got, slog.LevelError) {
				t.Errorf("log levels of the error = %v", got)
			}

			if got := be.logs.levels(tc.step + ": "); len(got) == 0 {
				t.Errorf("no log record of step %q", tc.step)
			}

			if userID == "" {
				// A sign-in that failed: an account may exist, a session never.
				if u, err := be.users.UserByIdentity(t.Context(), be.idp.Issuer(), "user-1"); err == nil {
					userID = u.ID
				}
			}
			after, linked := be.state(userID)
			switch {
			case tc.flow == "login":
				if after != 0 {
					t.Errorf("%d sessions left by a failed sign-in", after)
				}
			case after != sessions-tc.lost || linked != tc.linked:
				t.Errorf("%d sessions and %d identities, want %d and %d", after, linked, sessions-tc.lost, tc.linked)
			}
		})
	}
}

// The log record of a failed callback has the level the problem writer would
// give the error, and goes to the problem writer's logger.
func TestSSOCallbackErrorLogLevel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		err   error
		level slog.Level
	}{
		{"canceled", context.Canceled, slog.LevelDebug},
		{"deadline", context.DeadlineExceeded, slog.LevelWarn},
		{"store", errors.New("store down"), slog.LevelError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			own := &logRecords{}
			be := newBrokenEnv(t, nil, webapi.WithProblemWriter(&apperr.ProblemWriter{Status: webapi.Status, Logger: slog.New(own)}))
			c, callback, _ := be.begin("login")
			be.f.arm("UserByIdentity", 0, tc.err)
			c.get(callback)
			if got := own.levels(tc.err.Error()); !slices.Equal(got, []slog.Level{tc.level}) {
				t.Errorf("levels = %v, want %v", got, tc.level)
			}
		})
	}
}

// A rotation that is refused has audited itself.
func TestSSOReauthRefusedRotationIsAuditedOnce(t *testing.T) {
	t.Parallel()
	be := newBrokenEnv(t, &oidc.JITRules{})
	c, callback, _ := be.begin("reauth")
	before := len(be.sink.Events())
	be.f.arm("Create", 0, session.ErrUnauthorized)
	r := c.get(callback)
	if got := r.Header.Get("Location"); got != "/confirm?sso_error=failed" {
		t.Fatalf("callback: %d %q", r.Status, got)
	}
	evs := be.sink.Events()[before:]
	if len(evs) != 1 {
		t.Fatalf("audit: %+v", evs)
	}
}

// A callback for a provider that is not configured redirects, and nothing of
// the URL reaches the audit event.
func TestSSOCallbackUnknownProvider(t *testing.T) {
	t.Parallel()
	be := newBrokenEnv(t, nil)
	for _, tc := range []struct{ marker, flow string }{{"", "login"}, {"link", "link"}, {"reauth", "reauth"}} {
		c := be.newClient()
		var opts []reqOpt
		if tc.marker != "" {
			opts = append(opts, withHeader("Cookie", "webapi_sso_link="+tc.marker))
		}
		before := len(be.sink.Events())
		r := c.do(http.MethodGet, "/auth/sso/removed-idp/callback?state=chosen-state&code=chosen-code", nil, opts...)
		if got, want := r.Header.Get("Location"), failurePaths[tc.flow]+"?sso_error=failed"; r.Status != http.StatusSeeOther || got != want {
			t.Fatalf("%s: %d %q, want 303 %q", tc.flow, r.Status, got, want)
		}
		noSessionCookie(t, r)
		ev := onlyFailure(t, be.sink.Events()[before:], flowActions[tc.flow])
		if ev.Action != flowActions[tc.flow] || ev.Reason != "sso_unknown_provider" {
			t.Errorf("%s: audit %s %q", tc.flow, ev.Action, ev.Reason)
		}
		raw, err := json.Marshal(ev)
		if err != nil {
			t.Fatal(err)
		}
		if s := string(raw); strings.Contains(s, "removed-idp") || strings.Contains(s, "chosen-") {
			t.Errorf("%s: a value of the URL is in the event: %s", tc.flow, s)
		}
	}
}

// A sign-in refused after the provider's claims were verified names the
// subject; one refused before has none to name.
func TestSSORefusedSignInAuditsTheSubject(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, reason string
		jit          *oidc.JITRules
		arm          func(be *brokenEnv)
		tamper       bool
	}{
		{name: "unknown identity", reason: "sso_unknown_identity"},
		{name: "rules", reason: "sso_jit_", jit: &oidc.JITRules{EmailDomains: []string{"corp.example"}}},
		{name: "store refuses", reason: "sso_not_allowed", jit: &oidc.JITRules{}, arm: func(be *brokenEnv) {
			be.f.arm("CreateFederated", 0, webapi.ErrNotAllowed)
		}},
		{name: "account changed", reason: "account_changed", jit: &oidc.JITRules{}, arm: func(be *brokenEnv) {
			be.f.arm("UserByID", 0, webapi.ErrNotFound)
		}},
		{name: "before the claims", reason: "sso_refused", tamper: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			be := newBrokenEnv(t, tc.jit)
			c, callback, _ := be.begin("login")
			if tc.arm != nil {
				tc.arm(be)
			}
			if tc.tamper {
				callback = strings.Replace(callback, "state=", "state=AAAA", 1)
			}
			before := len(be.sink.Events())
			c.get(callback)
			ev := onlyFailure(t, be.sink.Events()[before:], "login")
			if !strings.HasPrefix(ev.Reason, tc.reason) {
				t.Errorf("reason = %q, want %q", ev.Reason, tc.reason)
			}
			issuer, subject := ev.Details["issuer"], ev.Details["subject"]
			if tc.tamper {
				if issuer != nil || subject != nil {
					t.Errorf("detail = %v", ev.Details)
				}
			} else if issuer != be.idp.Issuer() || subject != "user-1" {
				t.Errorf("detail = %v", ev.Details)
			}
		})
	}
}
