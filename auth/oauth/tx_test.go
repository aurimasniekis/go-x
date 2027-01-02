package oauth_test

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/oauth"
	"github.com/aurimasniekis/go-x/ratelimit"
)

var (
	errBusy  = errors.New("database is busy")
	errStore = errors.New("statement failed")
)

// txDB is a memory store with transactions: it rolls writes back, refuses
// writes outside the open transaction and can fail one method.
type txDB struct {
	*oauth.MemoryStore[grantPayload]

	t *testing.T

	mu     sync.Mutex
	open   *fakeTx
	begun  int
	busy   int    // roll back this many commits and run again
	fail   string // Tx method that fails
	failed int    // fail this many commits
	call   func(method string)
	audits []oauth.Event
}

type fakeTx struct {
	oauth.Querier // never called: the memory store ignores it

	after []func()
	audit []oauth.Event
}

func (f *fakeTx) AfterCommit(fn func()) { f.after = append(f.after, fn) }

func (d *txDB) run(ctx context.Context, name string, fn func(q oauth.TxQuerier) error) error {
	if !strings.HasPrefix(name, "oauth.") {
		d.t.Errorf("transaction name %q", name)
	}
	for {
		// As with database/sql, a canceled context does not commit.
		err := d.once(func(q oauth.TxQuerier) error {
			if err := fn(q); err != nil {
				return err
			}
			return ctx.Err()
		})
		if errors.Is(err, errBusy) {
			continue
		}
		return err
	}
}

// once runs fn in one transaction.
func (d *txDB) once(fn func(q oauth.TxQuerier) error) error {
	restore := d.Snapshot()
	tx := &fakeTx{}
	d.mu.Lock()
	d.open = tx
	d.begun++
	d.mu.Unlock()
	err := fn(tx)
	d.mu.Lock()
	d.open = nil
	if err == nil && d.busy > 0 {
		d.busy--
		err = errBusy
	}
	if err == nil && d.failed > 0 {
		d.failed--
		err = errStore
	}
	if err == nil {
		d.audits = append(d.audits, tx.audit...)
	}
	d.mu.Unlock()
	if err != nil {
		restore()
		return err
	}
	for _, f := range tx.after {
		f()
	}
	return nil
}

func (d *txDB) inside() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.open != nil
}

func (d *txDB) set(f func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	f()
}

func (d *txDB) transactions() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.begun
}

// outside fails the test for a plain store call during a transaction.
func (d *txDB) outside(method string) {
	if d.inside() {
		d.t.Errorf("%s called outside the open transaction", method)
	}
}

// through checks a Tx call and returns the injected failure.
func (d *txDB) through(method string, q oauth.Querier) error {
	d.mu.Lock()
	call := d.call
	d.mu.Unlock()
	if call != nil {
		call(method)
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if tx, ok := q.(*fakeTx); !ok || tx != d.open {
		d.t.Errorf("%s: not the querier of the open transaction", method)
	}
	if d.fail == method {
		return errStore
	}
	return nil
}

func (d *txDB) auditTx(_ context.Context, q oauth.TxQuerier, e oauth.Event) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	tx, ok := q.(*fakeTx)
	if !ok || tx != d.open {
		d.t.Errorf("audit hook for %s: not the querier of the open transaction", e.Type)
		return nil
	}
	if d.fail == "audit" || (d.fail == "audit reuse" && e.Type == oauth.EventReuseDetected) {
		return errStore
	}
	tx.audit = append(tx.audit, e)
	return nil
}

func (d *txDB) audited() []oauth.EventType {
	d.mu.Lock()
	defer d.mu.Unlock()
	var out []oauth.EventType
	for i := range d.audits {
		out = append(out, d.audits[i].Type)
	}
	return out
}

func (d *txDB) PutClient(ctx context.Context, c oauth.Client) error {
	d.outside("PutClient")
	return d.MemoryStore.PutClient(ctx, c)
}

func (d *txDB) PutGrant(ctx context.Context, g oauth.Grant[grantPayload]) error {
	d.outside("PutGrant")
	return d.MemoryStore.PutGrant(ctx, g)
}

func (d *txDB) PutToken(ctx context.Context, digest []byte, t oauth.TokenRecord) error {
	d.outside("PutToken")
	return d.MemoryStore.PutToken(ctx, digest, t)
}

func (d *txDB) RevokeGrant(ctx context.Context, id string, at time.Time) error {
	d.outside("RevokeGrant")
	return d.MemoryStore.RevokeGrant(ctx, id, at)
}

func (d *txDB) ClientTx(ctx context.Context, q oauth.Querier, id string) (oauth.Client, error) {
	if err := d.through("ClientTx", q); err != nil {
		return oauth.Client{}, err
	}
	return d.MemoryStore.ClientTx(ctx, q, id)
}

func (d *txDB) PutClientTx(ctx context.Context, q oauth.Querier, c oauth.Client) error {
	if err := d.through("PutClientTx", q); err != nil {
		return err
	}
	return d.MemoryStore.PutClientTx(ctx, q, c)
}

func (d *txDB) CountUnusedClientsTx(ctx context.Context, q oauth.Querier) (int, error) {
	if err := d.through("CountUnusedClientsTx", q); err != nil {
		return 0, err
	}
	return d.MemoryStore.CountUnusedClientsTx(ctx, q)
}

func (d *txDB) EvictOldestUnusedTx(ctx context.Context, q oauth.Querier, n int) error {
	if err := d.through("EvictOldestUnusedTx", q); err != nil {
		return err
	}
	return d.MemoryStore.EvictOldestUnusedTx(ctx, q, n)
}

func (d *txDB) RotateClientSecretTx(ctx context.Context, q oauth.Querier, id string, digest []byte, at time.Time) error {
	if err := d.through("RotateClientSecretTx", q); err != nil {
		return err
	}
	return d.MemoryStore.RotateClientSecretTx(ctx, q, id, digest, at)
}

func (d *txDB) MarkClientUsedTx(ctx context.Context, q oauth.Querier, id string, at time.Time) error {
	if err := d.through("MarkClientUsedTx", q); err != nil {
		return err
	}
	if d.gone() {
		return oauth.ErrNotFound
	}
	return d.MemoryStore.MarkClientUsedTx(ctx, q, id, at)
}

func (d *txDB) gone() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.fail == "client gone"
}

func (d *txDB) TakeRequestTx(ctx context.Context, q oauth.Querier, digest []byte) (oauth.PendingRequest, error) {
	if err := d.through("TakeRequestTx", q); err != nil {
		return oauth.PendingRequest{}, err
	}
	return d.MemoryStore.TakeRequestTx(ctx, q, digest)
}

func (d *txDB) PutCodeTx(ctx context.Context, q oauth.Querier, digest []byte, c oauth.CodeRecord) error {
	if err := d.through("PutCodeTx", q); err != nil {
		return err
	}
	return d.MemoryStore.PutCodeTx(ctx, q, digest, c)
}

func (d *txDB) CodeTx(ctx context.Context, q oauth.Querier, digest []byte) (oauth.CodeRecord, error) {
	if err := d.through("CodeTx", q); err != nil {
		return oauth.CodeRecord{}, err
	}
	return d.MemoryStore.CodeTx(ctx, q, digest)
}

func (d *txDB) TakeCodeTx(ctx context.Context, q oauth.Querier, digest []byte, at time.Time) (oauth.CodeRecord, error) {
	if err := d.through("TakeCodeTx", q); err != nil {
		return oauth.CodeRecord{}, err
	}
	return d.MemoryStore.TakeCodeTx(ctx, q, digest, at)
}

func (d *txDB) PutGrantTx(ctx context.Context, q oauth.Querier, g oauth.Grant[grantPayload]) error {
	if err := d.through("PutGrantTx", q); err != nil {
		return err
	}
	return d.MemoryStore.PutGrantTx(ctx, q, g)
}

func (d *txDB) GrantTx(ctx context.Context, q oauth.Querier, id string) (oauth.Grant[grantPayload], error) {
	if err := d.through("GrantTx", q); err != nil {
		return oauth.Grant[grantPayload]{}, err
	}
	return d.MemoryStore.GrantTx(ctx, q, id)
}

func (d *txDB) RevokeGrants(ctx context.Context, sel oauth.GrantSelector, reason string, at time.Time) ([]oauth.GrantRef, error) {
	d.outside("RevokeGrant")
	return d.MemoryStore.RevokeGrants(ctx, sel, reason, at)
}

func (d *txDB) RevokeGrantsTx(ctx context.Context, q oauth.Querier, sel oauth.GrantSelector, reason string, at time.Time) ([]oauth.GrantRef, error) {
	if err := d.through("RevokeGrantTx", q); err != nil {
		return nil, err
	}
	return d.MemoryStore.RevokeGrantsTx(ctx, q, sel, reason, at)
}

func (d *txDB) TouchGrant(ctx context.Context, id string, at time.Time) error {
	d.outside("TouchGrant")
	return d.MemoryStore.TouchGrant(ctx, id, at)
}

func (d *txDB) TouchGrantTx(ctx context.Context, q oauth.Querier, id string, at time.Time) error {
	if err := d.through("TouchGrantTx", q); err != nil {
		return err
	}
	return d.MemoryStore.TouchGrantTx(ctx, q, id, at)
}

func (d *txDB) RevokeGrantTx(ctx context.Context, q oauth.Querier, id string, at time.Time) error {
	if err := d.through("RevokeGrantTx", q); err != nil {
		return err
	}
	return d.MemoryStore.RevokeGrantTx(ctx, q, id, at)
}

func (d *txDB) PutTokenTx(ctx context.Context, q oauth.Querier, digest []byte, t oauth.TokenRecord) error {
	if err := d.through("PutTokenTx", q); err != nil {
		return err
	}
	return d.MemoryStore.PutTokenTx(ctx, q, digest, t)
}

func (d *txDB) TokenByDigestTx(ctx context.Context, q oauth.Querier, digest []byte) (oauth.TokenRecord, error) {
	if err := d.through("TokenByDigestTx", q); err != nil {
		return oauth.TokenRecord{}, err
	}
	return d.MemoryStore.TokenByDigestTx(ctx, q, digest)
}

func (d *txDB) MarkRefreshUsedTx(ctx context.Context, q oauth.Querier, id string, at time.Time) (bool, error) {
	if err := d.through("MarkRefreshUsedTx", q); err != nil {
		return false, err
	}
	return d.MemoryStore.MarkRefreshUsedTx(ctx, q, id, at)
}

// guardedBackoff fails the test when the backoff store is used while a
// transaction is open.
type guardedBackoff struct {
	ratelimit.BackoffStore

	d *txDB
}

func (g guardedBackoff) Get(ctx context.Context, key string) (ratelimit.BackoffState, bool, error) {
	g.d.outside("backoff Get")
	return g.BackoffStore.Get(ctx, key)
}

func (g guardedBackoff) Update(ctx context.Context, key string, u ratelimit.BackoffUpdate) (ratelimit.BackoffState, error) {
	g.d.outside("backoff Update")
	return g.BackoffStore.Update(ctx, key, u)
}

func (g guardedBackoff) Reset(ctx context.Context, key string) error {
	g.d.outside("backoff Reset")
	return g.BackoffStore.Reset(ctx, key)
}

type txEnv struct {
	*env

	db *txDB
}

// newTxEnv returns a server over a txDB. With transactor the server opens the
// transactions itself and audits in them.
func newTxEnv(t *testing.T, transactor bool, opts ...oauth.Option) *txEnv {
	t.Helper()
	d := &txDB{MemoryStore: oauth.NewMemoryStore[grantPayload](), t: t}
	clock, events := newClock(), &eventLog{}
	bucket := func() *ratelimit.Bucket { return ratelimit.NewBucket(1000, 1000, ratelimit.WithClock(clock.Now)) }
	all := []oauth.Option{
		oauth.WithIssuer(testIssuer),
		oauth.WithResource(testResource),
		oauth.WithScopes([]oauth.ScopeInfo{{Name: "read"}, {Name: "write"}}),
		oauth.WithDCR(0),
		oauth.WithConfidentialClients(),
		oauth.WithClock(clock.Now),
		oauth.WithAudit(func(ctx context.Context, e oauth.Event) {
			if d.inside() {
				t.Errorf("WithAudit got %s inside a transaction", e.Type)
			}
			events.hook(ctx, e)
		}),
		oauth.WithLimits(oauth.Limits{
			Register: bucket(), Authorize: bucket(), Token: bucket(), Revoke: bucket(),
			ClientAuth: ratelimit.NewBackoff(guardedBackoff{ratelimit.NewMemoryStore(), d}, ratelimit.WithClock(clock.Now)),
		}),
	}
	if transactor {
		all = append(all, oauth.WithTransactor(d.run), oauth.WithAuditTx(d.auditTx))
	}
	srv, err := oauth.New[grantPayload](d, append(all, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return &txEnv{env: &env{srv: srv, store: d.MemoryStore, clock: clock, events: events}, db: d}
}

func (e *txEnv) handle(t *testing.T, clientID string) string {
	t.Helper()
	h, oerr := e.srv.Authorize(t.Context(), testIP, e.params(clientID, testRedirect))
	if oerr != nil {
		t.Fatal(oerr)
	}
	return h
}

func queryOf(t *testing.T, raw string) url.Values {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u.Query()
}

func (e *txEnv) count(typ oauth.EventType) (hooked, audited int) {
	e.events.mu.Lock()
	for i := range e.events.events {
		if e.events.events[i].Type == typ {
			hooked++
		}
	}
	e.events.mu.Unlock()
	for _, a := range e.db.audited() {
		if a == typ {
			audited++
		}
	}
	return hooked, audited
}

var approval = oauth.Decision[grantPayload]{UserID: "user-1", Approve: true, Payload: grantPayload{Project: "p"}}

// inTx runs fn in a transaction of the test's own.
func inTx(ctx context.Context, e *txEnv, fn func(q oauth.TxQuerier) error) error {
	return e.db.run(ctx, "oauth.caller", fn)
}

func TestNewTransactionOptions(t *testing.T) {
	t.Parallel()
	run := func(context.Context, string, func(oauth.TxQuerier) error) error { return nil }
	hook := func(context.Context, oauth.TxQuerier, oauth.Event) error { return nil }
	plain := struct{ oauth.Store[grantPayload] }{oauth.NewMemoryStore[grantPayload]()}
	for name, c := range map[string]struct {
		store oauth.Store[grantPayload]
		opts  []oauth.Option
	}{
		"transactor without TxStore": {plain, []oauth.Option{oauth.WithTransactor(run)}},
		"audit without transactor":   {oauth.NewMemoryStore[grantPayload](), []oauth.Option{oauth.WithAuditTx(hook)}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := oauth.New(c.store, append(c.opts, oauth.WithIssuer(testIssuer))...)
			if !errors.Is(err, oauth.ErrInvalidOption) {
				t.Fatalf("err = %v, want ErrInvalidOption", err)
			}
		})
	}
}

func TestTxUnsupported(t *testing.T) {
	t.Parallel()
	store := oauth.NewMemoryStore[grantPayload]()
	srv, err := oauth.New[grantPayload](struct{ oauth.Store[grantPayload] }{store}, oauth.WithIssuer(testIssuer))
	if err != nil {
		t.Fatal(err)
	}
	ctx, q := t.Context(), oauth.NewTxQuerier(nil, nil)
	_, e1 := srv.DecideTx(ctx, q, "h", approval)
	_, e2 := srv.TokenTx(ctx, q, &oauth.TokenRequest{})
	_, e3 := srv.RevokeTx(ctx, q, &oauth.RevokeRequest{})
	e4 := srv.RevokeGrantTx(ctx, q, "u", "g")
	_, e5 := srv.RotateClientSecretTx(ctx, q, "c", 0)
	for i, err := range []error{e1, e2, e3, e4, e5} {
		if !errors.Is(err, oauth.ErrTxUnsupported) {
			t.Errorf("method %d: err = %v, want ErrTxUnsupported", i, err)
		}
	}
}

func TestDecideTxFailureLeavesNothing(t *testing.T) {
	t.Parallel()
	for _, fail := range []string{"TakeRequestTx", "PutGrantTx", "PutCodeTx", "MarkClientUsedTx", "audit"} {
		for _, approve := range []bool{true, false} {
			if !approve && fail != "TakeRequestTx" && fail != "audit" {
				continue
			}
			t.Run(fail+map[bool]string{true: " approve", false: " deny"}[approve], func(t *testing.T) {
				t.Parallel()
				e := newTxEnv(t, true)
				handle := e.handle(t, e.register(t))
				d := approval
				d.Approve = approve
				e.db.set(func() { e.db.fail = fail })
				err := inTx(t.Context(), e, func(q oauth.TxQuerier) error {
					_, err := e.srv.DecideTx(t.Context(), q, handle, d)
					return err
				})
				if !errors.Is(err, errStore) {
					t.Fatalf("DecideTx = %v, want the failure", err)
				}
				if gs, _ := e.srv.Grants(t.Context(), "user-1"); len(gs) != 0 {
					t.Fatalf("grants after rollback: %v", gs)
				}
				for _, typ := range []oauth.EventType{oauth.EventApproved, oauth.EventDenied} {
					if h, a := e.count(typ); h+a != 0 {
						t.Errorf("%s after rollback: hook %d, audit %d", typ, h, a)
					}
				}
				// The same through the server's own transaction.
				if _, err := e.srv.DecideWith(t.Context(), handle, d); !errors.Is(err, errStore) {
					t.Fatalf("DecideWith = %v, want the failure", err)
				}
				e.db.set(func() { e.db.fail = "" })
				if _, err := e.srv.DecideWith(t.Context(), handle, d); err != nil {
					t.Fatalf("the request cannot be decided again: %v", err)
				}
			})
		}
	}
}

func TestMarkClientUsedTxNotFoundIgnored(t *testing.T) {
	t.Parallel()
	e := newTxEnv(t, true)
	handle := e.handle(t, e.register(t))
	e.db.set(func() { e.db.fail = "client gone" })
	if _, err := e.srv.DecideWith(t.Context(), handle, approval); err != nil {
		t.Fatal(err)
	}
}

// TestCallerTransactions drives the Tx methods, each run twice as a busy
// retry does, with and without the transactional audit hook.
func TestCallerTransactions(t *testing.T) {
	t.Parallel()
	for name, transactor := range map[string]bool{"audit after commit": false, "audit in transaction": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newTxEnv(t, transactor)
			clientID := e.register(t)
			handle := e.handle(t, clientID)
			ctx := t.Context()
			once := func(typ oauth.EventType) {
				t.Helper()
				h, a := e.count(typ)
				if h+a != 1 || (transactor != (a == 1) && typ != oauth.EventRejected) {
					t.Errorf("%s: hook %d, audit %d", typ, h, a)
				}
			}

			var dec oauth.DecisionResult
			e.db.set(func() { e.db.busy = 1 })
			if err := inTx(t.Context(), e, func(q oauth.TxQuerier) (err error) {
				dec, err = e.srv.DecideTx(ctx, q, handle, approval)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			once(oauth.EventApproved)
			if dec.ClientID != clientID || dec.GrantID == "" {
				t.Fatalf("result = %+v", dec)
			}

			req, oerr := e.srv.PrepareToken(ctx, testIP, codeForm(clientID, queryOf(t, dec.RedirectURL).Get("code"), testRedirect, testVerifier), nil)
			if oerr != nil {
				t.Fatal(oerr)
			}
			token := func(req *oauth.TokenRequest) oauth.TokenResult {
				t.Helper()
				var res oauth.TokenResult
				if err := inTx(ctx, e, func(q oauth.TxQuerier) (err error) {
					res, err = e.srv.TokenTx(ctx, q, req)
					return err
				}); err != nil {
					t.Fatal(err)
				}
				return res
			}
			e.db.set(func() { e.db.busy = 1 })
			res := token(req)
			if res.Refused != nil || res.Response == nil || res.UserID != "user-1" || res.GrantID != dec.GrantID || res.ClientID != clientID {
				t.Fatalf("TokenTx = %+v", res)
			}
			once(oauth.EventTokenIssued)

			refresh, oerr := e.srv.PrepareToken(ctx, testIP, refreshForm(clientID, res.Response.RefreshToken), nil)
			if oerr != nil {
				t.Fatal(oerr)
			}
			e.db.set(func() { e.db.busy = 1 })
			next := token(refresh)
			if next.Response == nil {
				t.Fatalf("refresh = %+v", next)
			}
			once(oauth.EventTokenRefreshed)

			// The used refresh token again: refused, and the revocation
			// commits.
			e.db.set(func() { e.db.busy = 1 })
			reused := token(refresh)
			if reused.Response != nil || reused.Refused == nil || reused.Refused.Code != oauth.CodeInvalidGrant || reused.GrantID != dec.GrantID || reused.UserID != "user-1" {
				t.Fatalf("reuse = %+v", reused)
			}
			once(oauth.EventReuseDetected)
			once(oauth.EventRejected)
			if _, err := e.srv.Authenticate(ctx, next.Response.AccessToken); !errors.Is(err, oauth.ErrInvalidToken) {
				t.Fatalf("access token after reuse: %v", err)
			}
		})
	}
}

func TestReusedCodeTx(t *testing.T) {
	t.Parallel()
	e := newTxEnv(t, true)
	clientID := e.register(t)
	form := codeForm(clientID, e.approve(t, clientID, testRedirect).Get("code"), testRedirect, testVerifier)
	resp, oerr := e.srv.Token(t.Context(), testIP, form, nil)
	if oerr != nil {
		t.Fatal(oerr)
	}
	req, oerr := e.srv.PrepareToken(t.Context(), testIP, form, nil)
	if oerr != nil {
		t.Fatal(oerr)
	}
	var res oauth.TokenResult
	if err := inTx(t.Context(), e, func(q oauth.TxQuerier) (err error) {
		res, err = e.srv.TokenTx(t.Context(), q, req)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if res.Refused == nil || res.Response != nil || res.GrantID == "" {
		t.Fatalf("result = %+v", res)
	}
	if _, err := e.srv.Authenticate(t.Context(), resp.AccessToken); !errors.Is(err, oauth.ErrInvalidToken) {
		t.Fatalf("access token after replay: %v", err)
	}
}

// reuse sets up a code or refresh token that was used once and returns the
// form that replays it, with an access token of its grant.
func reuse(t *testing.T, e *txEnv, grantType string) (url.Values, string) {
	t.Helper()
	clientID := e.register(t)
	form := codeForm(clientID, e.approve(t, clientID, testRedirect).Get("code"), testRedirect, testVerifier)
	resp, oerr := e.srv.Token(t.Context(), testIP, form, nil)
	if oerr != nil {
		t.Fatal(oerr)
	}
	if grantType == "authorization_code" {
		return form, resp.AccessToken
	}
	form = refreshForm(clientID, resp.RefreshToken)
	next, oerr := e.srv.Token(t.Context(), testIP, form, nil)
	if oerr != nil {
		t.Fatal(oerr)
	}
	return form, next.AccessToken
}

// A reused code or refresh token ends the grant whatever goes wrong around
// the revocation.
func TestReuseRevocationSurvives(t *testing.T) {
	t.Parallel()
	for _, grantType := range []string{"authorization_code", "refresh_token"} {
		for _, broken := range []string{"audit hook", "commit", "hang up"} {
			t.Run(grantType+" "+broken, func(t *testing.T) {
				t.Parallel()
				e := newTxEnv(t, true)
				form, access := reuse(t, e, grantType)
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				e.db.set(func() {
					switch broken {
					case "audit hook":
						e.db.fail = "audit reuse"
					case "commit":
						e.db.failed = 1
					default:
						e.db.call = func(method string) {
							if method == "RevokeGrantTx" {
								cancel()
							}
						}
					}
				})
				_, oerr := e.srv.Token(ctx, testIP, form, nil)
				if oerr == nil {
					t.Fatal("the replay succeeded")
				}
				switch broken {
				case "audit hook":
					if oerr.Code != oauth.CodeServerError || !errors.Is(oerr, errStore) {
						t.Fatalf("err = %v (%v), want server_error with the hook's error", oerr, errors.Unwrap(oerr))
					}
				case "commit":
					if oerr.Code != oauth.CodeServerError {
						t.Fatalf("err = %v, want server_error", oerr)
					}
					// The entry was rolled back: WithAudit reports it.
					if h, a := e.count(oauth.EventReuseDetected); h != 1 || a != 0 {
						t.Errorf("reuse: hook %d, audit %d", h, a)
					}
				}
				if _, err := e.srv.Authenticate(t.Context(), access); !errors.Is(err, oauth.ErrInvalidToken) {
					t.Fatalf("access token after reuse: %v", err)
				}
			})
		}
		t.Run(grantType+" audit hook in the caller's transaction", func(t *testing.T) {
			t.Parallel()
			e := newTxEnv(t, true)
			form, access := reuse(t, e, grantType)
			req, oerr := e.srv.PrepareToken(t.Context(), testIP, form, nil)
			if oerr != nil {
				t.Fatal(oerr)
			}
			e.db.set(func() { e.db.fail = "audit reuse" })
			var res oauth.TokenResult
			if err := inTx(t.Context(), e, func(q oauth.TxQuerier) (err error) {
				res, err = e.srv.TokenTx(t.Context(), q, req)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if res.Refused == nil || res.Refused.Code != oauth.CodeServerError || !errors.Is(res.Refused, errStore) || res.GrantID == "" {
				t.Fatalf("result = %+v", res)
			}
			if _, err := e.srv.Authenticate(t.Context(), access); !errors.Is(err, oauth.ErrInvalidToken) {
				t.Fatalf("access token after reuse: %v", err)
			}
		})
	}
}

// A revocation that fails is reported, also when the second attempt fails.
func TestReuseRevocationFails(t *testing.T) {
	t.Parallel()
	e := newTxEnv(t, true)
	form, _ := reuse(t, e, "refresh_token")
	e.db.set(func() { e.db.fail = "RevokeGrantTx" })
	_, oerr := e.srv.Token(t.Context(), testIP, form, nil)
	if oerr == nil || oerr.Code != oauth.CodeServerError || !strings.Contains(errors.Unwrap(oerr).Error(), "revoke reused grant") {
		t.Fatalf("err = %v", oerr)
	}
}

// hangUp cancels the request just as the grant is revoked, and refuses to
// revoke on a canceled context.
type hangUp struct {
	oauth.Store[grantPayload]

	cancel *context.CancelFunc
}

func (h hangUp) RevokeGrant(ctx context.Context, id string, at time.Time) error {
	(*h.cancel)()
	if err := ctx.Err(); err != nil {
		return err
	}
	return h.Store.RevokeGrant(ctx, id, at)
}

func TestReuseRevocationHangUpWithoutTransactor(t *testing.T) {
	t.Parallel()
	cancel := context.CancelFunc(func() {})
	srv, err := oauth.New[grantPayload](hangUp{oauth.NewMemoryStore[grantPayload](), &cancel},
		oauth.WithIssuer(testIssuer), oauth.WithResource(testResource),
		oauth.WithScopes([]oauth.ScopeInfo{{Name: "read"}, {Name: "write"}}), oauth.WithDCR(0))
	if err != nil {
		t.Fatal(err)
	}
	e := &txEnv{env: &env{srv: srv}}
	form, access := reuse(t, e, "refresh_token")
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	cancel = stop
	if _, oerr := srv.Token(ctx, testIP, form, nil); oerr == nil || oerr.Code != oauth.CodeInvalidGrant {
		t.Fatalf("err = %v", oerr)
	}
	if ctx.Err() == nil {
		t.Fatal("the request was not canceled")
	}
	if _, err := srv.Authenticate(t.Context(), access); !errors.Is(err, oauth.ErrInvalidToken) {
		t.Fatalf("access token after reuse: %v", err)
	}
}

func TestHandlerWithTransactor(t *testing.T) {
	t.Parallel()
	e := newTxEnv(t, true)
	h := e.srv.Handler()
	post := func(path string, form url.Values) *httptest.ResponseRecorder {
		r := httptest.NewRequestWithContext(t.Context(), http.MethodPost, path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w
	}
	clientID, resp := e.tokens(t)
	form := refreshForm(clientID, resp.RefreshToken)
	if w := post("/oauth/token", form); w.Code != http.StatusOK {
		t.Fatalf("refresh: %d %s", w.Code, w.Body)
	}
	if w := post("/oauth/token", form); w.Code != http.StatusBadRequest {
		t.Fatalf("reuse: %d %s", w.Code, w.Body)
	}
	if gs, _ := e.srv.Grants(t.Context(), "user-1"); len(gs) != 0 {
		t.Fatalf("grant survived reuse: %v", gs)
	}
	if _, a := e.count(oauth.EventReuseDetected); a != 1 {
		t.Errorf("reuse audited %d times", a)
	}

	_, resp = e.tokens(t)
	clientID2, resp2 := e.tokens(t)
	// A foreign token changes nothing and opens no transaction, like a
	// malformed or unknown one.
	before := e.db.transactions()
	for _, tok := range []string{resp.AccessToken, "junk", "oauth_at_" + strings.Repeat("A", 43), "oauth_rt_" + strings.Repeat("A", 43)} {
		if w := post("/oauth/revoke", url.Values{"client_id": {clientID2}, "token": {tok}}); w.Code != http.StatusOK {
			t.Fatalf("revoke: %d %s", w.Code, w.Body)
		}
	}
	for _, f := range []url.Values{
		refreshForm(clientID2, "junk"),
		refreshForm(clientID2, "oauth_rt_"+strings.Repeat("A", 43)),
		refreshForm(clientID2, resp2.AccessToken),
		codeForm(clientID2, "junk", testRedirect, testVerifier),
		codeForm(clientID2, "oauth_ac_"+strings.Repeat("A", 43), testRedirect, testVerifier),
	} {
		if w := post("/oauth/token", f); w.Code != http.StatusBadRequest {
			t.Fatalf("token: %d %s", w.Code, w.Body)
		}
	}
	if _, err := e.srv.Decide(t.Context(), "junk", "user-1", true, grantPayload{}); !errors.Is(err, oauth.ErrUnknownRequest) {
		t.Fatalf("Decide: %v", err)
	}
	if n := e.db.transactions(); n != before {
		t.Errorf("%d transactions opened for unknown tokens", n-before)
	}

	// A store failure answers 500 and audits nothing as a change.
	e.db.set(func() { e.db.fail = "PutTokenTx" })
	if w := post("/oauth/token", refreshForm(clientID2, resp2.RefreshToken)); w.Code != http.StatusInternalServerError {
		t.Fatalf("failure: %d %s", w.Code, w.Body)
	}
	if !e.events.has(oauth.EventRejected, "server_error") {
		t.Error("no rejected event for the failure")
	}
	e.db.set(func() { e.db.fail = "" })
	if w := post("/oauth/token", refreshForm(clientID2, resp2.RefreshToken)); w.Code != http.StatusOK {
		t.Fatalf("after the failure: %d %s", w.Code, w.Body)
	}
	if w := post("/oauth/revoke", url.Values{"client_id": {clientID2}, "token": {resp2.AccessToken}}); w.Code != http.StatusOK {
		t.Fatalf("revoke: %d %s", w.Code, w.Body)
	}
	if _, a := e.count(oauth.EventRevoked); a != 1 {
		t.Errorf("revoked audited %d times", a)
	}
}

func TestRevokeAndGrantTx(t *testing.T) {
	t.Parallel()
	e := newTxEnv(t, true)
	ctx := t.Context()
	clientID, resp := e.tokens(t)
	req, oerr := e.srv.PrepareRevoke(ctx, testIP, url.Values{"client_id": {clientID}, "token": {resp.RefreshToken}}, nil)
	if oerr != nil {
		t.Fatal(oerr)
	}
	var res oauth.RevokeResult
	revoke := func(q oauth.TxQuerier) (err error) {
		res, err = e.srv.RevokeTx(ctx, q, req)
		return err
	}
	for _, fail := range []string{"TokenByDigestTx", "GrantTx", "RevokeGrantTx", "audit"} {
		e.db.set(func() { e.db.fail = fail })
		if err := inTx(t.Context(), e, revoke); !errors.Is(err, errStore) {
			t.Fatalf("%s: err = %v", fail, err)
		}
		if _, err := e.srv.Authenticate(ctx, resp.AccessToken); err != nil {
			t.Fatalf("%s: revoked despite the rollback: %v", fail, err)
		}
	}
	e.db.set(func() { e.db.fail = "" })
	if err := inTx(t.Context(), e, revoke); err != nil {
		t.Fatal(err)
	}
	if !res.Revoked || res.ClientID != clientID || res.UserID != "user-1" || res.GrantID == "" {
		t.Fatalf("result = %+v", res)
	}

	none, oerr := e.srv.PrepareRevoke(ctx, testIP, url.Values{"client_id": {clientID}, "token": {"junk"}}, nil)
	if oerr != nil {
		t.Fatal(oerr)
	}
	req = none
	if err := inTx(t.Context(), e, revoke); err != nil || res.Revoked {
		t.Fatalf("unknown token: %+v, %v", res, err)
	}

	_, resp = e.tokens(t)
	g, err := e.srv.Authenticate(ctx, resp.AccessToken)
	if err != nil {
		t.Fatal(err)
	}
	revokeGrant := func(q oauth.TxQuerier) error { return e.srv.RevokeGrantTx(ctx, q, "user-1", g.ID) }
	e.db.set(func() { e.db.fail = "audit" })
	if err := inTx(t.Context(), e, revokeGrant); !errors.Is(err, errStore) {
		t.Fatalf("err = %v", err)
	}
	if err := e.srv.RevokeGrant(ctx, "user-1", g.ID); !errors.Is(err, errStore) {
		t.Fatalf("err = %v", err)
	}
	e.db.set(func() { e.db.fail = "" })
	if err := inTx(t.Context(), e, revokeGrant); err != nil {
		t.Fatal(err)
	}
	if err := e.srv.RevokeGrant(ctx, "other", g.ID); !errors.Is(err, oauth.ErrNotFound) {
		t.Fatalf("foreign grant: %v", err)
	}
}

func TestRegisterAndRotateWithTransactor(t *testing.T) {
	t.Parallel()
	e := newTxEnv(t, true, oauth.WithDCR(1))
	ctx := t.Context()
	reg := oauth.Registration{RedirectURIs: []string{testRedirect}, TokenEndpointAuthMethod: "client_secret_post"}
	first, oerr := e.srv.Register(ctx, testIP, reg)
	if oerr != nil {
		t.Fatal(oerr)
	}
	for _, fail := range []string{"CountUnusedClientsTx", "EvictOldestUnusedTx", "PutClientTx", "audit"} {
		e.db.set(func() { e.db.fail = fail })
		if _, oerr := e.srv.Register(ctx, testIP, reg); oerr == nil || oerr.Status != 500 || !errors.Is(oerr, errStore) {
			t.Fatalf("%s: %v", fail, oerr)
		}
		if _, err := e.db.Client(ctx, first.ClientID); err != nil {
			t.Fatalf("%s: eviction stayed: %v", fail, err)
		}
	}
	if _, a := e.count(oauth.EventClientEvicted); a != 0 {
		t.Errorf("evicted audited %d times after rollbacks", a)
	}
	e.db.set(func() { e.db.fail = "" })

	var secret string
	rotate := func(q oauth.TxQuerier) (err error) {
		secret, err = e.srv.RotateClientSecretTx(ctx, q, first.ClientID, time.Minute)
		return err
	}
	for _, fail := range []string{"RotateClientSecretTx", "audit"} {
		e.db.set(func() { e.db.fail = fail })
		if err := inTx(t.Context(), e, rotate); !errors.Is(err, errStore) {
			t.Fatalf("%s: %v", fail, err)
		}
		if _, err := e.srv.RotateClientSecret(ctx, first.ClientID, 0); !errors.Is(err, errStore) {
			t.Fatalf("%s: %v", fail, err)
		}
	}
	e.db.set(func() { e.db.fail = "" })
	if err := inTx(t.Context(), e, rotate); err != nil || secret == "" {
		t.Fatal(err)
	}
	if _, err := e.srv.RotateClientSecret(ctx, first.ClientID, 0); err != nil {
		t.Fatal(err)
	}
	if _, a := e.count(oauth.EventClientSecretRotated); a != 2 {
		t.Errorf("rotated audited %d times", a)
	}
	if err := inTx(t.Context(), e, func(q oauth.TxQuerier) error {
		_, err := e.srv.RotateClientSecretTx(ctx, q, first.ClientID, -1)
		return err
	}); !errors.Is(err, oauth.ErrInvalidOption) {
		t.Errorf("negative grace: %v", err)
	}
	if _, oerr := e.srv.Register(ctx, testIP, reg); oerr != nil {
		t.Fatal(oerr)
	}
	for _, typ := range []oauth.EventType{oauth.EventClientEvicted, oauth.EventClientRegistered} {
		if h, a := e.count(typ); h != 0 || a == 0 {
			t.Errorf("%s: hook %d, audit %d", typ, h, a)
		}
	}
}

// Rate limits are taken by Prepare only, however often the transaction runs.
func TestTxUsesNoRateLimit(t *testing.T) {
	t.Parallel()
	var srvLimits oauth.Limits
	srvLimits.Token = ratelimit.NewBucket(0, 3)
	srvLimits.Revoke = ratelimit.NewBucket(0, 1)
	e := newTxEnv(t, false, oauth.WithLimits(srvLimits))
	ctx := t.Context()
	clientID := e.register(t)
	code := e.approve(t, clientID, testRedirect).Get("code")
	req, oerr := e.srv.PrepareToken(ctx, testIP, codeForm(clientID, code, testRedirect, testVerifier), nil)
	if oerr != nil {
		t.Fatal(oerr)
	}
	var res oauth.TokenResult
	e.db.set(func() { e.db.busy = 5 })
	if err := inTx(t.Context(), e, func(q oauth.TxQuerier) (err error) {
		res, err = e.srv.TokenTx(ctx, q, req)
		return err
	}); err != nil || res.Response == nil {
		t.Fatalf("%+v, %v", res, err)
	}
	for i := range 3 {
		_, oerr := e.srv.PrepareToken(ctx, testIP, refreshForm(clientID, res.Response.RefreshToken), nil)
		if limited := oerr != nil && oerr.Status == http.StatusTooManyRequests; limited != (i == 2) {
			t.Fatalf("request %d: %v", i, oerr)
		}
	}
}

func TestClientAuthOutsideTransaction(t *testing.T) {
	t.Parallel()
	e := newTxEnv(t, true)
	ctx := t.Context()
	out, oerr := e.srv.Register(ctx, testIP, oauth.Registration{RedirectURIs: []string{testRedirect}, TokenEndpointAuthMethod: "client_secret_basic"})
	if oerr != nil {
		t.Fatal(oerr)
	}
	code := e.approve(t, out.ClientID, testRedirect).Get("code")
	form := codeForm(out.ClientID, code, testRedirect, testVerifier)
	before := e.db.transactions()
	if _, oerr := e.srv.Token(ctx, testIP, form, &oauth.ClientAuth{ID: out.ClientID, Secret: "wrong"}); oerr == nil || oerr.Code != oauth.CodeInvalidClient {
		t.Fatalf("wrong secret: %v", oerr)
	}
	if e.db.transactions() != before {
		t.Error("a failed authentication opened a transaction")
	}
	e.clock.Advance(30 * time.Second) // past the backoff, within the code TTL
	if _, oerr := e.srv.Token(ctx, testIP, form, &oauth.ClientAuth{ID: out.ClientID, Secret: out.ClientSecret}); oerr != nil {
		t.Fatal(oerr)
	}
}

func TestTransactorMisbehaving(t *testing.T) {
	t.Parallel()
	errCommit := errors.New("commit failed")
	for name, run := range map[string]oauth.TxFunc{
		"never runs": func(context.Context, string, func(oauth.TxQuerier) error) error { return nil },
		"commit fails": func(_ context.Context, _ string, fn func(oauth.TxQuerier) error) error {
			_ = fn(oauth.NewTxQuerier(nil, func(func()) {}))
			return errCommit
		},
		"swallows the error": func(_ context.Context, _ string, fn func(oauth.TxQuerier) error) error {
			_ = fn(oauth.NewTxQuerier(nil, nil))
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, oauth.WithTransactor(run))
			if name == "swallows the error" {
				if err := e.srv.RevokeGrant(t.Context(), "user-1", "nope"); !errors.Is(err, oauth.ErrNotFound) {
					t.Fatalf("err = %v", err)
				}
				return
			}
			_, oerr := e.srv.Register(t.Context(), testIP, oauth.Registration{RedirectURIs: []string{testRedirect}})
			if oerr == nil || oerr.Status != 500 {
				t.Fatalf("err = %v", oerr)
			}
		})
	}
}

func TestNilRequests(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	q := oauth.NewTxQuerier((*sql.DB)(nil), nil)
	if _, err := e.srv.TokenTx(t.Context(), q, nil); err == nil {
		t.Error("TokenTx(nil) succeeded")
	}
	if _, err := e.srv.RevokeTx(t.Context(), q, nil); err == nil {
		t.Error("RevokeTx(nil) succeeded")
	}
	ran := false
	q.AfterCommit(func() { ran = true })
	if !ran {
		t.Error("a nil afterCommit runs at once")
	}
}
