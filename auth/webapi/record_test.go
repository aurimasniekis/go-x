package webapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/password"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/auth/webapi"
	"github.com/aurimasniekis/go-x/auth/webapi/webapitest"
)

var errAuditDown = errors.New("the audit log is down: SECRET-DETAIL")

// flakySink is an audit sink that can fail the success events of chosen
// actions. An eventTx keeps what it is given until it commits.
type flakySink struct {
	inner *audit.MemorySink
	mu    sync.Mutex
	fail  map[string]bool
	// cause is what a failing write returns. Default: errAuditDown.
	cause error
}

func (s *flakySink) down() error {
	if s.cause != nil {
		return s.cause
	}
	return errAuditDown
}

func (s *flakySink) breakOn(actions ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail = map[string]bool{}
	for _, a := range actions {
		s.fail[a] = true
	}
}

func (s *flakySink) failing(e audit.Event) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.fail[e.Action] && e.Outcome == audit.OutcomeSuccess
}

func (s *flakySink) Write(ctx context.Context, e audit.Event) error {
	if s.failing(e) {
		return s.down()
	}
	return s.inner.Write(ctx, e)
}

func (s *flakySink) WriteTx(ctx context.Context, q audit.Querier, e audit.Event) error {
	if s.failing(e) {
		return s.down()
	}
	if tx, ok := q.(*eventTx); ok {
		tx.events = append(tx.events, e)
		return nil
	}
	return s.inner.Write(ctx, e)
}

// eventTx is a transaction that keeps its events until it commits. One that is
// dropped has rolled back.
type eventTx struct {
	session.Querier
	events []audit.Event
	after  []func()
}

func (tx *eventTx) AfterCommit(f func()) { tx.after = append(tx.after, f) }

func (tx *eventTx) commit(ctx context.Context, sink *audit.MemorySink) {
	for i := range tx.events {
		_ = sink.Write(ctx, tx.events[i])
	}
	for _, f := range tx.after {
		f()
	}
}

// recordStore is a user store that changes the context of each write the API
// audits on the way to the MemoryStore.
type recordStore struct {
	*webapitest.MemoryStore
	// via makes the write; next is the write itself, without its record unless
	// via keeps it.
	via func(ctx context.Context, next func(context.Context) error) error
}

func (s recordStore) ReplacePasswordHash(ctx context.Context, id, old, fresh string) (won bool, err error) {
	err = s.via(ctx, func(ctx context.Context) error {
		won, err = s.MemoryStore.ReplacePasswordHash(ctx, id, old, fresh)
		return err
	})
	return won, err
}

func (s recordStore) BeginTOTP(ctx context.Context, id string, secret []byte) error {
	return s.via(ctx, func(ctx context.Context) error { return s.MemoryStore.BeginTOTP(ctx, id, secret) })
}

func (s recordStore) EnableTOTP(ctx context.Context, id string, secret []byte, step int64, codes [][]byte) (won bool, err error) {
	err = s.via(ctx, func(ctx context.Context) error {
		won, err = s.MemoryStore.EnableTOTP(ctx, id, secret, step, codes)
		return err
	})
	return won, err
}

func (s recordStore) DisableTOTP(ctx context.Context, id string) error {
	return s.via(ctx, func(ctx context.Context) error { return s.MemoryStore.DisableTOTP(ctx, id) })
}

func (s recordStore) ReplaceRecoveryCodes(ctx context.Context, id string, codes [][]byte) error {
	return s.via(ctx, func(ctx context.Context) error { return s.MemoryStore.ReplaceRecoveryCodes(ctx, id, codes) })
}

func (s recordStore) UseRecoveryCode(ctx context.Context, id, code string, digest []byte) (won bool, err error) {
	err = s.via(ctx, func(ctx context.Context) error {
		won, err = s.MemoryStore.UseRecoveryCode(ctx, id, code, digest)
		return err
	})
	return won, err
}

func (s recordStore) CreateFederated(ctx context.Context, c oidc.Claims) (u webapi.User, err error) {
	err = s.via(ctx, func(ctx context.Context) error {
		u, err = s.MemoryStore.CreateFederated(ctx, c)
		return err
	})
	return u, err
}

func (s recordStore) LinkIdentity(ctx context.Context, id, iss, sub string) error {
	return s.via(ctx, func(ctx context.Context) error { return s.MemoryStore.LinkIdentity(ctx, id, iss, sub) })
}

func (s recordStore) UnlinkIdentity(ctx context.Context, id, iss, sub string) error {
	return s.via(ctx, func(ctx context.Context) error { return s.MemoryStore.UnlinkIdentity(ctx, id, iss, sub) })
}

type via = func(context.Context, func(context.Context) error) error

// supports keeps the record, so the MemoryStore calls it.
func supports(ctx context.Context, next func(context.Context) error) error { return next(ctx) }

// ignores is a store without support for the record.
func ignores(ctx context.Context, next func(context.Context) error) error {
	return next(webapi.ContextWithChangeRecord(ctx, nil))
}

// inTx is a store with transactions: it writes, then calls the record with its
// transaction and commits.
func (s *strict) inTx(ctx context.Context, next func(context.Context) error) error {
	record, ok := webapi.ChangeRecordFrom(ctx)
	if err := next(webapi.ContextWithChangeRecord(ctx, nil)); err != nil || !ok {
		return err
	}
	tx := &eventTx{}
	if err := record(ctx, tx, webapi.Stored{}); err != nil {
		return fmt.Errorf("store: %w", err)
	}
	tx.commit(ctx, s.sink.inner)
	return nil
}

// strict is an env with WithStrictAudit and a sink that can fail.
type strict struct {
	*ssoEnv
	sink     *flakySink
	store    *checkedTokenStore
	sessions *sessionFaults
	log      *logRecords
	text     *strings.Builder
}

type strictSetup struct {
	// via makes the audited writes of the user store. Default: supports.
	via func(*strict) via
	// off leaves out WithStrictAudit.
	off   bool
	jit   bool
	extra []webapi.Option
}

func newStrict(t *testing.T, set strictSetup) *strict {
	t.Helper()
	s := &strict{sink: &flakySink{}, log: &logRecords{}, text: &strings.Builder{}}
	var jit *oidc.JITRules
	if set.jit {
		jit = &oidc.JITRules{}
	}
	s.ssoEnv = newSSOEnvWith(t, newIDP(t), jit, func(e *env) {
		s.sink.inner = e.sink
		v := supports
		if set.via != nil {
			v = set.via(s)
		}
		e.wrapUsers = func(webapi.UserStore) webapi.UserStore { return recordStore{MemoryStore: e.users, via: v} }
		s.store = &checkedTokenStore{MemoryStore: token.NewMemoryStore[webapi.TokenScope]()}
		var err error
		e.tokens, err = token.NewManager[webapi.TokenScope](token.MustFormat("tapp", "at"), s.store, token.WithClock(e.now))
		if err != nil {
			t.Fatal(err)
		}
		s.sessions = &sessionFaults{MemoryStore: session.NewMemoryStore()}
		e.sessions, err = session.NewManager(s.sessions, session.WithClock(e.now))
		if err != nil {
			t.Fatal(err)
		}
	}, append([]webapi.Option{
		webapi.WithRecorder(audit.New(s.sink)),
		webapi.WithLogger(slog.New(slog.NewTextHandler(&syncWriter{b: s.text}, nil))),
	}, append(set.extra, strictOption(set.off)...)...)...)
	return s
}

func strictOption(off bool) []webapi.Option {
	if off {
		return nil
	}
	return []webapi.Option{webapi.WithStrictAudit()}
}

type syncWriter struct {
	mu sync.Mutex
	b  *strings.Builder
}

func (w *syncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

// checkedTokenStore records the revocation of a token where a real store does,
// in Revoke.
type checkedTokenStore struct {
	*token.MemoryStore[webapi.TokenScope]
}

func (s *checkedTokenStore) Revoke(ctx context.Context, id string, at time.Time) error {
	rec, err := s.Get(ctx, id)
	if err != nil {
		return err
	}
	if record, ok := webapi.ChangeRecordFrom(ctx); ok && !rec.Revoked() {
		if err := record(ctx, nil, webapi.Stored{}); err != nil {
			return fmt.Errorf("token store: %w", err)
		}
	}
	return s.MemoryStore.Revoke(ctx, id, at)
}

// sessionFaults fails or widens calls of the session store.
type sessionFaults struct {
	*session.MemoryStore
	mu sync.Mutex
	// create and revokeUser are returned by those calls; endAll makes
	// RevokeUser end the excepted session too; revokeID is returned by
	// RevokeID.
	create, revokeUser, revokeID error
	endAll                       bool
	// reasons are those Revoke was given.
	reasons []string
}

func (s *sessionFaults) Revoke(ctx context.Context, digest []byte, reason string, at time.Time) error {
	s.set(func(s *sessionFaults) { s.reasons = append(s.reasons, reason) })
	return s.MemoryStore.Revoke(ctx, digest, reason, at)
}

// takenBack fails t unless a session was revoked because of the audit log.
func (s *sessionFaults) takenBack(t *testing.T) {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if !slices.Contains(s.reasons, "audit_failed") || slices.Contains(s.reasons, "account_changed") {
		t.Errorf("revoke reasons: %v", s.reasons)
	}
}

func (s *sessionFaults) set(f func(*sessionFaults)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	f(s)
}

func (s *sessionFaults) Create(ctx context.Context, v session.Session, digest, csrf []byte) error {
	s.mu.Lock()
	err := s.create
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return s.MemoryStore.Create(ctx, v, digest, csrf)
}

func (s *sessionFaults) RevokeUser(ctx context.Context, userID, exceptID, reason string, at time.Time) (int64, error) {
	s.mu.Lock()
	err, endAll := s.revokeUser, s.endAll
	s.mu.Unlock()
	if err != nil {
		return 0, err
	}
	if endAll {
		exceptID = ""
	}
	return s.MemoryStore.RevokeUser(ctx, userID, exceptID, reason, at)
}

func (s *sessionFaults) RevokeID(ctx context.Context, userID, id, reason string, at time.Time) error {
	s.mu.Lock()
	err := s.revokeID
	s.mu.Unlock()
	if err != nil {
		return err
	}
	return s.MemoryStore.RevokeID(ctx, userID, id, reason, at)
}

// events returns the events of an action.
func (s *strict) events(action string) []audit.Event {
	var out []audit.Event
	all := s.env.sink.Events()
	for i := range all {
		if all[i].Action == action {
			out = append(out, all[i])
		}
	}
	return out
}

// one returns the only event of an action.
func (s *strict) one(action string) audit.Event {
	s.t.Helper()
	evs := s.events(action)
	if len(evs) != 1 {
		s.t.Fatalf("%d events of %s, want 1: %v", len(evs), action, s.actions())
	}
	return evs[0]
}

// successes counts the successful events of an action.
func (s *strict) successes(action string) int {
	n := 0
	evs := s.events(action)
	for i := range evs {
		if evs[i].Outcome == audit.OutcomeSuccess {
			n++
		}
	}
	return n
}

func (s *strict) live(userID string) int {
	s.t.Helper()
	list, err := s.env.sessions.List(context.Background(), userID)
	if err != nil {
		s.t.Fatal(err)
	}
	return len(list)
}

// account is all of a user that the audited writes change.
func (s *strict) account(userID string) string {
	s.t.Helper()
	u, _ := s.users.User(userID)
	ids, err := s.users.Identities(context.Background(), userID)
	if err != nil {
		s.t.Fatal(err)
	}
	return fmt.Sprintf("%q %q %t %d codes, %d identities, %d tokens",
		u.PasswordHash, u.TOTPSecret, u.TOTPEnabled, s.users.UnusedCodes(userID), len(ids), s.liveTokens(userID))
}

// liveTokens returns how many API tokens of the user still work: the store
// does not list revoked ones.
func (s *strict) liveTokens(userID string) int {
	s.t.Helper()
	recs, err := s.store.List(context.Background(), token.Filter{OwnerID: userID})
	if err != nil {
		s.t.Fatal(err)
	}
	return len(recs)
}

// auditedChange is one change that is stored together with its event.
type auditedChange struct {
	action string
	// prepare signs in and returns the request that makes the change.
	prepare func(s *strict, c *client) func() resp
	// userID whose account changes; default "id-alice".
	userID string
	// status of an answer that made the change; default 200.
	status int
	// details of the event of a store without support.
	details []string
}

const newPassword = "a long enough new passphrase"

func auditedChanges() []auditedChange {
	signedIn := func(s *strict, c *client) {
		s.addUser("alice", "member")
		c.login("alice")
	}
	return []auditedChange{
		{action: "password.change", details: []string{"sessions_revoked"}, prepare: func(s *strict, c *client) func() resp {
			signedIn(s, c)
			return func() resp {
				return c.post("/auth/password", map[string]string{"current_password": goodPassword, "new_password": newPassword})
			}
		}},
		{action: "mfa.enroll_begin", prepare: func(s *strict, c *client) func() resp {
			signedIn(s, c)
			return func() resp { return c.postEmpty("/auth/2fa/enroll") }
		}},
		{action: "mfa.enable", prepare: func(s *strict, c *client) func() resp {
			signedIn(s, c)
			r := c.postEmpty("/auth/2fa/enroll")
			c.wantStatus(r, http.StatusOK, "")
			secret := decodeSecret(s.t, r.str("secret"))
			return func() resp { return c.post("/auth/2fa/confirm", map[string]string{"code": s.totpCode(secret, 0)}) }
		}},
		{action: "mfa.disable", status: http.StatusNoContent, prepare: func(s *strict, c *client) func() resp {
			signedIn(s, c)
			c.enableTOTP()
			return func() resp { return c.postEmpty("/auth/2fa/disable") }
		}},
		{action: "mfa.recovery_codes_regenerate", prepare: func(s *strict, c *client) func() resp {
			signedIn(s, c)
			c.enableTOTP()
			return func() resp { return c.postEmpty("/auth/2fa/recovery-codes") }
		}},
		{action: "mfa.recovery_code_used", prepare: func(s *strict, c *client) func() resp {
			signedIn(s, c)
			_, codes := c.enableTOTP()
			c.wantStatus(c.postEmpty("/auth/logout"), http.StatusNoContent, "")
			c.login2FAPending("alice")
			return func() resp { return c.post("/auth/login/2fa", map[string]string{"recovery_code": codes[0]}) }
		}},
		{action: "token.revoke", status: http.StatusNoContent, prepare: func(s *strict, c *client) func() resp {
			signedIn(s, c)
			r := c.post("/auth/tokens", map[string]string{"name": "ci"})
			c.wantStatus(r, http.StatusCreated, "")
			return func() resp { return c.delete("/auth/tokens/" + r.str("id")) }
		}},
		{action: "identity.unlink", status: http.StatusNoContent, details: []string{"issuer", "sessions_ended"}, prepare: func(s *strict, c *client) func() resp {
			signedIn(s, c)
			s.linkFlow(c, "")
			id := s.identityIDs(c)[0]
			return func() resp { return c.delete("/auth/identities/" + id) }
		}},
		{action: "identity.link", status: http.StatusSeeOther, details: []string{"issuer", "provider"}, prepare: func(s *strict, c *client) func() resp {
			signedIn(s, c)
			r := c.postEmpty("/auth/sso/idp/link")
			c.wantStatus(r, http.StatusOK, "")
			cb := s.idp.Authorize(s.t.Context(), r.str("url"))
			return func() resp { return c.get(cb.RequestURI()) }
		}},
		{action: "user.signup", userID: "sso-user-1", status: http.StatusSeeOther, details: []string{"method"}, prepare: func(s *strict, c *client) func() resp {
			r := c.get("/auth/sso/idp/start")
			cb := s.idp.Authorize(s.t.Context(), r.Header.Get("Location"))
			return func() resp { return c.get(cb.RequestURI()) }
		}},
	}
}

func keys(m map[string]any) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	slices.Sort(out)
	return out
}

// Every change is stored with its event by a store that supports the record,
// and recorded after the change, with the same actor and request, for one that
// does not.
func TestStrictAuditRecordsAccountChanges(t *testing.T) {
	t.Parallel()
	for _, tc := range auditedChanges() {
		t.Run(tc.action, func(t *testing.T) {
			t.Parallel()
			run := func(t *testing.T, v via) audit.Event {
				t.Helper()
				s := newStrict(t, strictSetup{jit: true, via: func(*strict) via { return v }})
				c := s.newClient()
				call := tc.prepare(s, c)
				before := len(s.events(tc.action))
				status := tc.status
				if status == 0 {
					status = http.StatusOK
				}
				c.wantStatus(call(), status, "")
				evs := s.events(tc.action)[before:]
				if len(evs) != 1 || evs[0].Outcome != audit.OutcomeSuccess {
					t.Fatalf("events of %s: %+v", tc.action, evs)
				}
				return evs[0]
			}
			with, without := run(t, supports), run(t, ignores)
			if got := keys(without.Details); !slices.Equal(got, tc.details) {
				t.Errorf("details without support: %v, want %v", got, tc.details)
			}
			// The session, token and identity IDs differ between the two runs.
			for _, e := range []*audit.Event{&with, &without} {
				if e.Actor.Run != "" {
					e.Actor.Run = "a session"
				}
				if e.Target.Kind != "user" {
					e.Target.ID = ""
				}
			}
			if with.Actor != without.Actor || with.Actor.ID == "" {
				t.Errorf("actor: %+v by the store, %+v by the handler", with.Actor, without.Actor)
			}
			if with.Meta != without.Meta || with.Meta.Via != "http" || !with.Meta.IP.IsValid() {
				t.Errorf("meta: %+v by the store, %+v by the handler", with.Meta, without.Meta)
			}
			if !reflect.DeepEqual(with.Target, without.Target) {
				t.Errorf("target: %+v by the store, %+v by the handler", with.Target, without.Target)
			}
		})
	}
}

// With a failing sink, a store that supports the record stores nothing.
func TestStrictAuditFailsAccountChanges(t *testing.T) {
	t.Parallel()
	for _, tc := range auditedChanges() {
		t.Run(tc.action, func(t *testing.T) {
			t.Parallel()
			s := newStrict(t, strictSetup{jit: true})
			c := s.newClient()
			call := tc.prepare(s, c)
			userID := tc.userID
			if userID == "" {
				userID = "id-alice"
			}
			before, events := s.account(userID), s.successes(tc.action)
			s.sink.breakOn(tc.action)
			r := call()
			if tc.action == "identity.link" || tc.action == "user.signup" {
				if r.Status != http.StatusSeeOther || !strings.HasSuffix(r.Header.Get("Location"), "sso_error=failed") {
					t.Fatalf("got %d %q", r.Status, r.Header.Get("Location"))
				}
			} else {
				wantInternal(t, r)
			}
			if after := s.account(userID); after != before {
				t.Errorf("the account changed: %s, was %s", after, before)
			}
			if s.successes(tc.action) != events {
				t.Errorf("a success was recorded: %v", s.actions())
			}
			if tc.action == "identity.link" {
				if e := s.one(tc.action); e.Reason != "internal_error" || e.Details["taken_back"] != nil {
					t.Errorf("identity.link: %+v", e)
				}
			}
		})
	}
}

// Without support the change stands and the failure is only logged.
func TestStrictAuditWithoutSupportOnlyLogs(t *testing.T) {
	t.Parallel()
	s := newStrict(t, strictSetup{via: func(*strict) via { return ignores }})
	s.addUser("alice", "member")
	c := s.newClient()
	c.login("alice")
	s.sink.breakOn("mfa.enroll_begin")
	c.wantStatus(c.postEmpty("/auth/2fa/enroll"), http.StatusOK, "")
}

func TestStrictAuditTakesTheStoreAtItsCommit(t *testing.T) {
	t.Parallel()
	enroll := func(t *testing.T, v func(*strict) via) (*strict, resp) {
		t.Helper()
		s := newStrict(t, strictSetup{via: v})
		s.addUser("alice", "member")
		c := s.newClient()
		c.login("alice")
		return s, c.postEmpty("/auth/2fa/enroll")
	}
	// enrolling runs f for the write of BeginTOTP.
	enrolling := func(f func(s *strict, ctx context.Context, record webapi.ChangeRecord, write func() error) error) func(*strict) via {
		return func(s *strict) via {
			return func(ctx context.Context, next func(context.Context) error) error {
				record, ok := webapi.ChangeRecordFrom(ctx)
				if !ok {
					return next(ctx)
				}
				return f(s, ctx, record, func() error { return next(webapi.ContextWithChangeRecord(ctx, nil)) })
			}
		}
	}
	t.Run("a rolled back record and a commit without one", func(t *testing.T) {
		t.Parallel()
		s, r := enroll(t, enrolling(func(_ *strict, ctx context.Context, record webapi.ChangeRecord, write func() error) error {
			if err := record(ctx, &eventTx{}, webapi.Stored{}); err != nil {
				return err
			}
			return write()
		}))
		if r.Status != http.StatusOK {
			t.Fatalf("%d %s", r.Status, r.Raw)
		}
		s.one("mfa.enroll_begin")
	})
	t.Run("a retried transaction", func(t *testing.T) {
		t.Parallel()
		s, r := enroll(t, enrolling(func(s *strict, ctx context.Context, record webapi.ChangeRecord, write func() error) error {
			if err := record(ctx, &eventTx{}, webapi.Stored{}); err != nil { // busy
				return err
			}
			tx := &eventTx{}
			if err := record(ctx, tx, webapi.Stored{}); err != nil {
				return err
			}
			if err := write(); err != nil {
				return err
			}
			tx.commit(ctx, s.sink.inner)
			// Once stored, another call does nothing.
			again := &eventTx{}
			err := record(ctx, again, webapi.Stored{})
			if len(again.events) != 0 || len(again.after) != 0 {
				return errors.New("recorded twice")
			}
			return err
		}))
		if r.Status != http.StatusOK {
			t.Fatalf("%d %s", r.Status, r.Raw)
		}
		s.one("mfa.enroll_begin")
	})
	t.Run("an error after the record", func(t *testing.T) {
		t.Parallel()
		s, r := enroll(t, enrolling(func(_ *strict, ctx context.Context, record webapi.ChangeRecord, _ func() error) error {
			if err := record(ctx, &eventTx{}, webapi.Stored{}); err != nil {
				return err
			}
			return errInjected
		}))
		wantInternal(t, r)
		if n := len(s.events("mfa.enroll_begin")); n != 0 {
			t.Errorf("%d events", n)
		}
	})
}

// A sink that cannot write in a transaction fails every change of a store that
// has one.
func TestStrictAuditNeedsATxSink(t *testing.T) {
	t.Parallel()
	s := newStrict(t, strictSetup{
		via:   func(s *strict) via { return s.inTx },
		extra: []webapi.Option{webapi.WithRecorder(audit.New(audit.SinkFunc(func(context.Context, audit.Event) error { return nil })))},
	})
	s.addUser("alice", "member")
	c := s.newClient()
	c.login("alice")
	wantInternal(t, c.postEmpty("/auth/2fa/enroll"))
	if !strings.Contains(s.text.String(), audit.ErrTxUnsupported.Error()) || !strings.Contains(s.text.String(), "webapi: record mfa.enroll_begin") {
		t.Errorf("log: %s", s.text)
	}
}

func TestStrictAuditStoreWithTransactions(t *testing.T) {
	t.Parallel()
	s := newStrict(t, strictSetup{via: func(s *strict) via { return s.inTx }})
	s.addUser("alice", "member")
	c := s.newClient()
	c.login("alice")
	c.wantStatus(c.postEmpty("/auth/2fa/enroll"), http.StatusOK, "")
	s.one("mfa.enroll_begin")
}

func TestStrictAuditPasswordChangeSessions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		fault   func(*sessionFaults)
		sink    string
		status  int
		outcome audit.Outcome
		reason  string
	}{
		{name: "counted", status: http.StatusOK, outcome: audit.OutcomeSuccess},
		{name: "ending fails", fault: func(f *sessionFaults) { f.revokeUser = errInjected }, status: http.StatusInternalServerError, outcome: audit.OutcomeFailure, reason: "internal_error"},
		{name: "rotating fails", fault: func(f *sessionFaults) { f.create = errInjected }, status: http.StatusInternalServerError, outcome: audit.OutcomeFailure, reason: "internal_error"},
		{name: "the session ended", fault: func(f *sessionFaults) { f.endAll = true }, status: http.StatusUnauthorized, outcome: audit.OutcomeFailure, reason: "session_ended"},
		{name: "the second event fails", sink: "password.change_sessions", status: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newStrict(t, strictSetup{})
			s.addUser("alice", "member")
			other := s.newClient()
			other.login("alice")
			c := s.newClient()
			c.login("alice")
			if tc.fault != nil {
				s.sessions.set(tc.fault)
			}
			s.sink.breakOn(tc.sink)
			r := c.post("/auth/password", map[string]string{"current_password": goodPassword, "new_password": newPassword})
			c.wantStatus(r, tc.status, "")
			if first := s.one("password.change"); first.Outcome != audit.OutcomeSuccess || first.Details != nil {
				t.Errorf("password.change: %+v", first)
			}
			if tc.sink != "" {
				return
			}
			second := s.one("password.change_sessions")
			if second.Outcome != tc.outcome || second.Reason != tc.reason {
				t.Errorf("password.change_sessions: %+v", second)
			}
			if tc.outcome == audit.OutcomeSuccess && second.Details["sessions_revoked"] != int64(1) {
				t.Errorf("details: %#v", second.Details)
			}
		})
	}
}

func TestStrictAuditUnlinkSessions(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, sink string
		fault      error
		status     int
		outcome    audit.Outcome
	}{
		{name: "counted", status: http.StatusNoContent, outcome: audit.OutcomeSuccess},
		{name: "ending fails", fault: errInjected, status: http.StatusInternalServerError, outcome: audit.OutcomeFailure},
		{name: "the second event fails", sink: "identity.unlink_sessions", status: http.StatusNoContent},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newStrict(t, strictSetup{})
			s.addUser("alice", "member")
			c := s.newClient()
			c.login("alice")
			s.linkFlow(c, "")
			id := s.identityIDs(c)[0]
			s.flow(s.newClient(), "/auth/sso/idp/start")
			s.sessions.set(func(f *sessionFaults) { f.revokeID = tc.fault })
			s.sink.breakOn(tc.sink)
			c.wantStatus(c.delete("/auth/identities/"+id), tc.status, "")
			if first := s.one("identity.unlink"); first.Details["issuer"] != s.idp.Issuer() || len(first.Details) != 1 {
				t.Errorf("identity.unlink: %+v", first)
			}
			if tc.sink != "" {
				return
			}
			second := s.one("identity.unlink_sessions")
			if second.Outcome != tc.outcome || second.Details["issuer"] != s.idp.Issuer() {
				t.Errorf("identity.unlink_sessions: %+v", second)
			}
			if tc.outcome == audit.OutcomeSuccess && second.Details["sessions_ended"] != 1 {
				t.Errorf("details: %#v", second.Details)
			}
		})
	}
}

// A link the check refuses after it is stored is taken back, and the log says
// so.
func TestStrictAuditLinkTakenBack(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// keep makes the unlink fail; off and without leave the event to the
		// handler.
		keep, off, without bool
		detail             string
	}{
		{name: "taken back", detail: "taken_back"},
		{name: "kept", keep: true, detail: "link_kept"},
		{name: "a store without support", without: true},
		{name: "without the option", off: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var writes int
			s := newStrict(t, strictSetup{off: tc.off, via: func(s *strict) via {
				return func(ctx context.Context, next func(context.Context) error) error {
					writes++
					if _, ok := webapi.ChangeRecordFrom(ctx); ok && writes == 2 {
						t.Error("the unlink that takes the link back carries a record")
					}
					if writes == 2 && tc.keep {
						return errInjected // the unlink
					}
					if tc.without {
						ctx = webapi.ContextWithChangeRecord(ctx, nil)
					}
					err := next(ctx)
					if writes == 1 {
						// The session ends right after the link.
						if _, rerr := s.env.sessions.RevokeUser(context.WithoutCancel(ctx), "id-alice", "", "reset"); rerr != nil {
							return rerr
						}
					}
					return err
				}
			}})
			s.addUser("alice", "member")
			c := s.newClient()
			c.login("alice")
			r := s.linkFlow(c, "")
			if r.Header.Get("Location") != "/login?sso_error=failed" {
				t.Fatalf("%d %q", r.Status, r.Header.Get("Location"))
			}
			evs := s.events("identity.link")
			if tc.detail == "" {
				if len(evs) != 1 || evs[0].Outcome != audit.OutcomeFailure || evs[0].Details["taken_back"] != nil {
					t.Fatalf("events: %+v", evs)
				}
				return
			}
			if len(evs) != 2 || evs[0].Outcome != audit.OutcomeSuccess || evs[1].Outcome != audit.OutcomeFailure ||
				evs[1].Reason != "account_changed" || evs[1].Details[tc.detail] != true || evs[0].Target != evs[1].Target {
				t.Fatalf("events: %+v", evs)
			}
		})
	}
}

// The store reports an error although the link and its event are committed.
// The handler unlinks, and the log says whether that worked.
func TestStrictAuditLinkCommittedThenError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, detail string
		keep         bool
	}{
		{name: "taken back", detail: "taken_back"},
		{name: "kept", keep: true, detail: "link_kept"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var writes int
			s := newStrict(t, strictSetup{via: func(*strict) via {
				return func(ctx context.Context, next func(context.Context) error) error {
					writes++
					if writes == 2 && tc.keep {
						return errInjected // the unlink
					}
					if err := next(ctx); err != nil || writes != 1 {
						return err
					}
					return errInjected
				}
			}})
			s.addUser("alice", "member")
			c := s.newClient()
			c.login("alice")
			if r := s.linkFlow(c, ""); r.Header.Get("Location") != "/login?sso_error=failed" {
				t.Fatalf("%d %q", r.Status, r.Header.Get("Location"))
			}
			evs := s.events("identity.link")
			if len(evs) != 2 || evs[0].Outcome != audit.OutcomeSuccess || evs[1].Reason != "internal_error" || evs[1].Details[tc.detail] != true {
				t.Fatalf("events: %+v", evs)
			}
		})
	}
}

// A context error of the sink is a failure of the server, not of the request:
// 500, logged once as an error.
func TestStrictAuditHandOutSinkContextErrors(t *testing.T) {
	t.Parallel()
	for _, cause := range []error{context.DeadlineExceeded, context.Canceled} {
		t.Run(cause.Error(), func(t *testing.T) {
			t.Parallel()
			s := newStrict(t, strictSetup{extra: []webapi.Option{webapi.WithRecorder(audit.New(audit.SinkFunc(
				func(_ context.Context, e audit.Event) error {
					if e.Action == "login" {
						return cause
					}
					return nil
				})))}})
			s.addUser("alice", "member")
			r := s.newClient().post("/auth/login", map[string]string{"username": "alice", "password": goodPassword})
			s.newClient().wantStatus(r, http.StatusInternalServerError, "internal_error")
			log := s.text.String()
			if strings.Count(log, cause.Error()) != 1 || strings.Count(log, "webapi:") != 1 ||
				!strings.Contains(log, "level=ERROR") || !strings.Contains(log, "webapi: record login: ") {
				t.Errorf("log: %s", log)
			}
		})
	}
}

// The rehash of an old password hash at sign-in carries no record.
func TestStrictAuditRehashCarriesNoRecord(t *testing.T) {
	t.Parallel()
	var writes, records int
	s := newStrict(t, strictSetup{via: func(*strict) via {
		return func(ctx context.Context, next func(context.Context) error) error {
			writes++
			if _, ok := webapi.ChangeRecordFrom(ctx); ok {
				records++
			}
			return next(ctx)
		}
	}})
	old := testParams
	old.Time++
	h, err := password.New(password.WithParams(old))
	if err != nil {
		t.Fatal(err)
	}
	hash, err := h.Hash(t.Context(), goodPassword)
	if err != nil {
		t.Fatal(err)
	}
	s.users.Add(webapi.User{ID: "id-alice", Username: "alice", PasswordHash: hash})
	s.newClient().login("alice")
	if u, _ := s.users.User("id-alice"); u.PasswordHash == hash {
		t.Fatal("the password was not rehashed")
	}
	if writes != 1 || records != 0 {
		t.Errorf("%d of %d writes carried a record", records, writes)
	}
}

// The event the store writes names the actor and client of the request,
// whatever the context of the store says.
func TestStrictAuditIgnoresTheStoreContext(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		via  func(*strict) via
	}{
		{"without a transaction", func(*strict) via { return supports }},
		{"in a transaction", func(s *strict) via { return s.inTx }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newStrict(t, strictSetup{via: func(s *strict) via {
				write := tc.via(s)
				return func(ctx context.Context, next func(context.Context) error) error {
					if record, ok := webapi.ChangeRecordFrom(ctx); ok {
						ctx = webapi.ContextWithChangeRecord(ctx, func(ctx context.Context, q session.TxQuerier, st webapi.Stored) error {
							// The user of the request, as the store knows them.
							own := audit.WithActor(ctx, audit.Actor{Kind: audit.KindUser, ID: "id-alice", Via: "the store"})
							return record(audit.WithMeta(own, audit.Meta{UserAgent: "the store", Via: "job"}), q, st)
						})
					}
					return write(ctx, next)
				}
			}})
			s.addUser("alice", "member")
			c := s.newClient()
			c.login("alice")
			c.wantStatus(c.postEmpty("/auth/2fa/enroll"), http.StatusOK, "")
			e := s.one("mfa.enroll_begin")
			if e.Actor.ID != "id-alice" || e.Actor.Via != "session" || e.Meta.Via != "http" || !strings.HasPrefix(e.Meta.UserAgent, "Go-http-client") || !e.Meta.IP.IsValid() {
				t.Errorf("actor %+v, meta %+v", e.Actor, e.Meta)
			}
		})
	}
}

func TestStrictAuditHandOut(t *testing.T) {
	t.Parallel()
	password := map[string]string{"username": "alice", "password": goodPassword}
	noCookie := func(t *testing.T, r resp) {
		t.Helper()
		for _, c := range r.Header.Values("Set-Cookie") {
			if strings.HasPrefix(c, "session=") {
				t.Errorf("a session cookie: %s", c)
			}
		}
	}
	t.Run("sign-in", func(t *testing.T) {
		t.Parallel()
		s := newStrict(t, strictSetup{})
		s.addUser("alice", "member")
		c := s.newClient()
		c.login("alice")
		old := c.cookieValue("session")
		s.sink.breakOn("login")
		r := c.post("/auth/login", password)
		wantInternal(t, r)
		noCookie(t, r)
		s.sessions.takenBack(t)
		if s.live("id-alice") != 1 || c.cookieValue("session") != old || c.get("/auth/me").json()["authenticated"] != true {
			t.Error("the earlier session is not the only live one")
		}
		if !strings.Contains(s.text.String(), "webapi: record login") {
			t.Errorf("log: %s", s.text)
		}
	})
	t.Run("SSO sign-in", func(t *testing.T) {
		t.Parallel()
		s := newStrict(t, strictSetup{jit: true})
		s.sink.breakOn("login")
		c := s.newClient()
		r := s.flow(c, "/auth/sso/idp/start")
		if r.Header.Get("Location") != "/login?sso_error=failed" {
			t.Fatalf("%d %q", r.Status, r.Header.Get("Location"))
		}
		noCookie(t, r)
		if s.live("sso-user-1") != 0 {
			t.Error("a session is left")
		}
		if e := s.one("login"); e.Outcome != audit.OutcomeFailure || e.Reason != "internal_error" {
			t.Errorf("login: %+v", e)
		}
	})
	for _, tc := range []struct{ action, path string }{
		{"mfa.verify", "/auth/login/2fa"},
		{"session.reauth", "/auth/reauth"},
	} {
		t.Run(tc.action, func(t *testing.T) {
			t.Parallel()
			s := newStrict(t, strictSetup{})
			s.addUser("alice", "member")
			c := s.newClient()
			c.login("alice")
			secret, _ := c.enableTOTP()
			c.wantStatus(c.postEmpty("/auth/logout"), http.StatusNoContent, "")
			c.login2FAPending("alice")
			s.sink.breakOn(tc.action)
			r := c.post(tc.path, map[string]string{"code": s.totpCode(secret, 1)})
			wantInternal(t, r)
			noCookie(t, r)
			s.sessions.takenBack(t)
			if s.live("id-alice") != 0 {
				t.Error("a session is left")
			}
		})
	}
	t.Run("SSO reauthentication", func(t *testing.T) {
		t.Parallel()
		s := newStrict(t, strictSetup{jit: true})
		c := s.newClient()
		s.flow(c, "/auth/sso/idp/start")
		c.get("/auth/me")
		s.sink.breakOn("session.reauth")
		r := s.flow(c, "/auth/sso/idp/start?reauth=1")
		if r.Header.Get("Location") != "/login?sso_error=failed" {
			t.Fatalf("%d %q", r.Status, r.Header.Get("Location"))
		}
		noCookie(t, r)
		if s.live("sso-user-1") != 0 {
			t.Error("a session is left")
		}
	})
	t.Run("token", func(t *testing.T) {
		t.Parallel()
		s := newStrict(t, strictSetup{})
		s.addUser("alice", "member")
		c := s.newClient()
		c.login("alice")
		s.sink.breakOn("token.issue")
		r := c.post("/auth/tokens", map[string]string{"name": "ci"})
		wantInternal(t, r)
		if r.str("token") != "" {
			t.Error("the response holds the token")
		}
		if list := c.get("/auth/tokens"); s.liveTokens("id-alice") != 0 {
			t.Errorf("the token is not revoked: %s", list.Raw)
		}
	})
	t.Run("without the option", func(t *testing.T) {
		t.Parallel()
		s := newStrict(t, strictSetup{off: true})
		s.addUser("alice", "member")
		s.sink.breakOn("login", "token.issue")
		c := s.newClient()
		c.login("alice")
		c.wantStatus(c.post("/auth/tokens", map[string]string{"name": "ci"}), http.StatusCreated, "")
	})
}

// With a working sink each request that hands out a session or a token has one
// success event.
func TestStrictAuditHandOutRecordsOnce(t *testing.T) {
	t.Parallel()
	s := newStrict(t, strictSetup{jit: true})
	s.addUser("alice", "member")
	c := s.newClient()
	c.login("alice")
	secret, _ := c.enableTOTP()
	c.wantStatus(c.postEmpty("/auth/logout"), http.StatusNoContent, "")
	c.login2FAPending("alice")
	c.wantStatus(c.post("/auth/login/2fa", map[string]string{"code": s.totpCode(secret, 1)}), http.StatusOK, "")
	s.advance(time.Minute)
	c.wantStatus(c.post("/auth/reauth", map[string]string{"code": s.totpCode(secret, 0)}), http.StatusOK, "")
	c.wantStatus(c.post("/auth/tokens", map[string]string{"name": "ci"}), http.StatusCreated, "")
	for action, want := range map[string]int{"login": 2, "mfa.verify": 1, "session.reauth": 1, "token.issue": 1} {
		if got := s.successes(action); got != want {
			t.Errorf("%d successes of %s, want %d: %v", got, action, want, s.actions())
		}
	}

	sso := s.newClient()
	s.flow(sso, "/auth/sso/idp/start")
	sso.get("/auth/me")
	s.flow(sso, "/auth/sso/idp/start?reauth=1")
	for action, want := range map[string]int{"user.signup": 1, "login": 3, "session.reauth": 2} {
		if got := s.successes(action); got != want {
			t.Errorf("%d successes of %s, want %d: %v", got, action, want, s.actions())
		}
	}
}

// Ending access never waits for the audit log.
func TestStrictAuditDoesNotBlockEndingSessions(t *testing.T) {
	t.Parallel()
	s := newStrict(t, strictSetup{})
	s.addUser("alice", "member")
	c, other := s.newClient(), s.newClient()
	c.login("alice")
	other.login("alice")
	s.sink.breakOn("session.revoke", "session.revoke_others", "logout")
	var target string
	var list []map[string]any
	if err := json.Unmarshal(c.get("/auth/sessions").Raw, &list); err != nil {
		t.Fatal(err)
	}
	for _, v := range list {
		if v["current"] != true {
			target, _ = v["id"].(string)
		}
	}
	c.wantStatus(c.delete("/auth/sessions/"+target), http.StatusNoContent, "")
	c.wantStatus(c.postEmpty("/auth/logout/others"), http.StatusOK, "")
	c.wantStatus(c.postEmpty("/auth/logout"), http.StatusNoContent, "")
	if s.live("id-alice") != 0 {
		t.Error("a session is left")
	}
}

func TestStrictAuditNeedsARecorder(t *testing.T) {
	t.Parallel()
	e := newEnv(t, nil)
	_, err := webapi.New(webapi.Config{
		PublicURL: "https://app.example.com", Users: e.users, Sessions: e.sessions, RBAC: e.rbac, Domain: "app",
		RecoveryKey: e.secret,
	}, webapi.WithStrictAudit())
	if !errors.Is(err, webapi.ErrInvalidOption) {
		t.Errorf("New: %v", err)
	}
}

func TestNoChangeRecordWithoutStrictAudit(t *testing.T) {
	t.Parallel()
	var seen, writes int
	s := newStrict(t, strictSetup{off: true, via: func(*strict) via {
		return func(ctx context.Context, next func(context.Context) error) error {
			writes++
			if _, ok := webapi.ChangeRecordFrom(ctx); ok {
				seen++
			}
			return next(ctx)
		}
	}})
	s.addUser("alice", "member")
	c := s.newClient()
	c.login("alice")
	c.enableTOTP()
	c.wantStatus(c.postEmpty("/auth/2fa/disable"), http.StatusNoContent, "")
	if writes == 0 || seen != 0 {
		t.Errorf("%d of %d writes carried a record", seen, writes)
	}
}

var _ session.TxQuerier = (*eventTx)(nil)

// login2FAPending signs in with the password only.
func (c *client) login2FAPending(name string) {
	c.t.Helper()
	r := c.post("/auth/login", map[string]string{"username": name, "password": goodPassword})
	c.wantStatus(r, http.StatusOK, "")
}
