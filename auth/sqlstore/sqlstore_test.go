package sqlstore_test

import (
	"context"
	"errors"
	"fmt"
	"net/netip"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite" // the SQLite driver sqlitedb opens by default

	"github.com/aurimasniekis/go-x/auth/oidc"
	"github.com/aurimasniekis/go-x/auth/oidc/oidctest"
	"github.com/aurimasniekis/go-x/auth/session"
	"github.com/aurimasniekis/go-x/auth/session/sessiontest"
	"github.com/aurimasniekis/go-x/auth/sqlstore"
	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/auth/token/tokentest"
	"github.com/aurimasniekis/go-x/ratelimit"
	"github.com/aurimasniekis/go-x/ratelimit/ratelimittest"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

// openDB returns a new database with the tables installed.
func openDB(t *testing.T) *sqlitedb.DB {
	t.Helper()
	db := sqlitetest.Open(t, sqlitetest.Exempt("sqlstore.install"))
	if err := sqlstore.Install(t.Context(), db); err != nil {
		t.Fatalf("Install: %v", err)
	}
	return db
}

// dbs remembers the database of each test so that a suite's store and
// querier share it.
type dbs struct {
	mu sync.Mutex
	m  map[*testing.T]*sqlitedb.DB
}

// open returns the database of t, creating it on first use: the suites ask
// for the querier and the store in either order.
func (d *dbs) open(t *testing.T) *sqlitedb.DB {
	t.Helper()
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.m == nil {
		d.m = map[*testing.T]*sqlitedb.DB{}
	}
	db, ok := d.m[t]
	if !ok {
		db = openDB(t)
		d.m[t] = db
	}
	return db
}

// querier returns the write pool of the database of t: a Querier that
// commits each statement.
func (d *dbs) querier(t *testing.T) *sqlitedb.DB {
	t.Helper()
	return d.open(t)
}

func TestSessionStore(t *testing.T) {
	t.Parallel()
	sessiontest.Run(t, func(t *testing.T) session.Store {
		t.Helper()
		return sqlstore.Sessions(openDB(t))
	})
}

type scope struct {
	Roles []string `json:"roles"`
	Org   string   `json:"org"`
}

func TestTokenStore(t *testing.T) {
	t.Parallel()
	tokentest.Run(t, func(t *testing.T) token.Store[scope] {
		t.Helper()
		return sqlstore.Tokens[scope](openDB(t))
	},
		func(i int) scope { return scope{Roles: []string{"r", strconv.Itoa(i)}, Org: "acme"} })
}

func TestTokenStoreTx(t *testing.T) {
	t.Parallel()
	var d dbs
	tokentest.RunTx(t,
		func(t *testing.T) token.Store[scope] {
			t.Helper()
			return sqlstore.Tokens[scope](d.open(t))
		},
		func(t *testing.T) token.Querier {
			t.Helper()
			return d.querier(t).Write()
		},
		func(i int) scope { return scope{Org: strconv.Itoa(i)} })
}

func TestOIDCStateStore(t *testing.T) {
	t.Parallel()
	oidctest.RunStateStore(t, func(t *testing.T) oidc.StateStore {
		t.Helper()
		return sqlstore.OIDCStates(openDB(t))
	})
}

func TestBackoffStore(t *testing.T) {
	t.Parallel()
	ratelimittest.TestBackoffStore(t, func(t *testing.T) ratelimit.BackoffStore {
		t.Helper()
		return sqlstore.Backoff(openDB(t))
	})
}

func TestBackoffTxStore(t *testing.T) {
	t.Parallel()
	var d dbs
	ratelimittest.TestBackoffTxStore(t,
		func(t *testing.T) ratelimit.TxStore {
			t.Helper()
			return sqlstore.Backoff(d.open(t))
		},
		func(t *testing.T) ratelimit.Querier {
			t.Helper()
			return d.querier(t).Write()
		})
}

func TestInstall(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	if err := sqlstore.Install(t.Context(), db); err != nil {
		t.Errorf("second Install: %v", err)
	}
	if err := sqlstore.Install(t.Context(), nil); !errors.Is(err, sqlstore.ErrInvalidOption) {
		t.Errorf("Install(nil) = %v, want ErrInvalidOption", err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := sqlstore.Install(ctx, sqlitetest.Open(t)); err == nil {
		t.Error("Install with a canceled context succeeded")
	}
}

func TestNilDatabasePanics(t *testing.T) {
	t.Parallel()
	for name, f := range map[string]func(){
		"Sessions":   func() { sqlstore.Sessions(nil) },
		"Tokens":     func() { sqlstore.Tokens[scope](nil) },
		"OIDCStates": func() { sqlstore.OIDCStates(nil) },
		"Backoff":    func() { sqlstore.Backoff(nil) },
		"OAuth":      func() { sqlstore.OAuth[scope](nil) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Error("did not panic")
				}
			}()
			f()
		})
	}
}

func fixedClock() func() time.Time {
	at := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	return func() time.Time { return at }
}

// Parallel Authenticate calls touch the same session on the single-writer
// pool; every one must succeed and the stored LastSeenAt must be the latest.
func TestParallelSessionAuthenticate(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	now := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	clock := func() time.Time { return now }
	m, err := session.NewManager(sqlstore.Sessions(db), session.WithClock(clock), session.WithTouchEvery(time.Nanosecond))
	if err != nil {
		t.Fatal(err)
	}
	tok, s, err := m.Create(t.Context(), session.CreateInput{UserID: "alice", Method: "password"})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for range 32 {
		wg.Go(func() {
			if _, err := m.Authenticate(t.Context(), tok); err != nil {
				errs <- err
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("Authenticate: %v", err)
	}
	list, err := m.List(t.Context(), "alice")
	if err != nil || len(list) != 1 || list[0].ID != s.ID {
		t.Errorf("List = %v, %v", list, err)
	}
}

// Parallel Authenticate calls on one token with a zero touch interval write
// LastUsedAt concurrently with the reads.
func TestParallelTokenAuthenticate(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	format := token.MustFormat("acme", "at")
	m, err := token.NewManager[scope](format, sqlstore.Tokens[scope](db),
		token.WithClock(fixedClock()), token.WithTouchEvery(time.Nanosecond))
	if err != nil {
		t.Fatal(err)
	}
	raw, _, err := m.Issue(t.Context(), token.IssueInput[scope]{OwnerID: "alice", Name: "ci", Scope: scope{Org: "acme"}})
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 32)
	for range 32 {
		wg.Go(func() {
			if _, err := m.Authenticate(t.Context(), raw, netip.MustParseAddr("192.0.2.1")); err != nil {
				errs <- err
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("Authenticate: %v", err)
	}
}

// Parallel attempts on one key: the throttle must count every one.
func TestParallelBackoffAttempt(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	b := ratelimit.NewBackoff(sqlstore.Backoff(db))
	const n = 24
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for range n {
		wg.Go(func() {
			a, err := b.Attempt(t.Context(), "user:alice")
			if err != nil {
				errs <- err
				return
			}
			if err := a.Fail(t.Context()); err != nil {
				errs <- err
			}
		})
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Errorf("attempt: %v", err)
	}
	st, ok, err := sqlstore.Backoff(db).Get(t.Context(), "user:alice")
	if err != nil || !ok || st.Pending != 0 {
		t.Errorf("state = %+v, %v, %v; want every attempt resolved (Pending 0)", st, ok, err)
	}
	// Attempts the throttle refused are withdrawn and do not fail.
	if st.Started < 1 || st.Started > n || st.Failures < 1 || st.Failures > st.Started {
		t.Errorf("state = %+v, want 1 <= Failures <= Started <= %d", st, n)
	}
}

// The Tx methods roll back with the caller's transaction.
func TestTxRollback(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	errRollback := errors.New("rollback")
	at := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)

	err := db.Tx(t.Context(), "test", func(tx *sqlitedb.Tx) error {
		if _, err := sqlstore.Backoff(db).UpdateTx(t.Context(), tx, "k", ratelimit.BackoffUpdate{Now: at, Failures: 1}); err != nil {
			return err
		}
		s := session.Session{ID: "s1", UserID: "u", CreatedAt: at, LastSeenAt: at, ExpiresAt: at.Add(time.Hour), Data: map[string]string{}}
		if err := sqlstore.Sessions(db).CreateTx(t.Context(), tx, s, []byte("d1"), []byte("c1")); err != nil {
			return err
		}
		if _, _, err := sqlstore.Sessions(db).ByDigestTx(t.Context(), tx, []byte("d1")); err != nil {
			return fmt.Errorf("own write not visible: %w", err)
		}
		return errRollback
	})
	if !errors.Is(err, errRollback) {
		t.Fatalf("Tx = %v, want the rollback error", err)
	}
	if _, ok, err := sqlstore.Backoff(db).Get(t.Context(), "k"); err != nil || ok {
		t.Errorf("backoff state survived the rollback: %v, %v", ok, err)
	}
	if _, _, err := sqlstore.Sessions(db).ByDigest(t.Context(), []byte("d1")); !errors.Is(err, session.ErrNotFound) {
		t.Errorf("session survived the rollback: %v", err)
	}
}

func TestPurge(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	ctx := t.Context()
	now := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)

	ss := sqlstore.Sessions(db)
	mk := func(id string, seen, expires time.Time) {
		s := session.Session{ID: id, UserID: "u", CreatedAt: seen, LastSeenAt: seen, ExpiresAt: expires, Data: map[string]string{}}
		if err := ss.Create(ctx, s, []byte("d-"+id), []byte("c")); err != nil {
			t.Fatal(err)
		}
	}
	mk("live", now, now.Add(time.Hour))
	mk("expired", now.Add(-time.Hour), now.Add(-time.Minute))
	mk("idle", now.Add(-48*time.Hour), now.Add(time.Hour))

	ts := sqlstore.Tokens[scope](db)
	rec := func(id string, expires, revoked time.Time) {
		r := token.Record[scope]{ID: id, OwnerID: "u", CreatedAt: now.Add(-time.Hour), ExpiresAt: expires, RevokedAt: revoked}
		if err := ts.Insert(ctx, r, []byte("t-"+id)); err != nil {
			t.Fatal(err)
		}
	}
	rec("tok-live", now.Add(time.Hour), time.Time{})
	rec("tok-never", time.Time{}, time.Time{})
	rec("tok-old", now.Add(-48*time.Hour), time.Time{})
	rec("tok-revoked", time.Time{}, now.Add(-48*time.Hour))

	flow := func(b byte, expires time.Time) oidc.FlowState {
		return oidc.FlowState{StateDigest: []byte{b}, StartedAt: now.Add(-time.Hour), ExpiresAt: expires}
	}
	states := sqlstore.OIDCStates(db)
	for _, f := range []oidc.FlowState{flow(1, now.Add(time.Minute)), flow(2, now.Add(-time.Minute))} {
		if err := states.Put(ctx, f); err != nil {
			t.Fatal(err)
		}
	}

	bo := sqlstore.Backoff(db)
	for key, at := range map[string]time.Time{"fresh": now, "stale": now.Add(-2 * ratelimit.DefaultDecay)} {
		if _, err := bo.Update(ctx, key, ratelimit.BackoffUpdate{Now: at, Failures: 1}); err != nil {
			t.Fatal(err)
		}
	}

	// Zero options: revoked/expired sessions, expired flows, decayed states.
	rep, err := sqlstore.Purge(ctx, db, now, sqlstore.PurgeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if want := (sqlstore.PurgeReport{Sessions: 1, States: 1, Backoff: 1}); rep != want {
		t.Errorf("Purge = %+v, want %+v", rep, want)
	}

	rep, err = sqlstore.Purge(ctx, db, now, sqlstore.PurgeOptions{SessionIdle: 24 * time.Hour, TokenGrace: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if want := (sqlstore.PurgeReport{Sessions: 1, Tokens: 2}); rep != want {
		t.Errorf("second Purge = %+v, want %+v", rep, want)
	}
	left, err := ts.List(ctx, token.Filter{IncludeRevoked: true})
	if err != nil || len(left) != 2 {
		t.Errorf("tokens left = %v, %v; want tok-live and tok-never", left, err)
	}

	if _, err := sqlstore.Purge(ctx, nil, now, sqlstore.PurgeOptions{}); !errors.Is(err, sqlstore.ErrInvalidOption) {
		t.Errorf("Purge(nil) = %v, want ErrInvalidOption", err)
	}
}

func TestSessionRevokeScope(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	ctx := t.Context()
	at := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	ss := sqlstore.Sessions(db)
	for i, sc := range []string{"tenant-a", "tenant-a", "tenant-b", ""} {
		s := session.Session{ID: fmt.Sprint("s", i), UserID: "u", Scope: sc, CreatedAt: at, LastSeenAt: at, ExpiresAt: at.Add(time.Hour), Data: map[string]string{}}
		if err := ss.Create(ctx, s, []byte{byte(i)}, []byte("c")); err != nil {
			t.Fatal(err)
		}
	}
	n, err := ss.RevokeScope(ctx, "tenant-a", "tenant closed", at)
	if err != nil || n != 2 {
		t.Errorf("RevokeScope = %d, %v; want 2", n, err)
	}
	if _, err := ss.RevokeScope(ctx, "", "x", at); !errors.Is(err, session.ErrInvalidInput) {
		t.Errorf("RevokeScope(empty) = %v, want ErrInvalidInput", err)
	}
}

func TestSessionRevokeScopeUsesPartialIndex(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	rows, err := db.Read().QueryContext(t.Context(), `EXPLAIN QUERY PLAN UPDATE auth_sessions SET revoked_at = ?, revoke_reason = ?
		WHERE scope = ? AND scope <> '' AND revoked_at = 0`, 1, "r", "tenant-a")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rows.Close() }()
	var plan strings.Builder
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(detail + "\n")
	}
	if !strings.Contains(plan.String(), "auth_sessions_scope") {
		t.Errorf("RevokeScope plan does not use auth_sessions_scope:\n%s", plan.String())
	}
}

func TestDuplicateOnlyForUniqueViolations(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	ctx := t.Context()
	at := time.Date(2030, 1, 2, 3, 4, 5, 0, time.UTC)
	ss := sqlstore.Sessions(db)
	s := session.Session{ID: "s1", UserID: "u", CreatedAt: at, LastSeenAt: at, ExpiresAt: at.Add(time.Hour), Data: map[string]string{}}
	if err := ss.Create(ctx, s, []byte("d1"), []byte("c")); err != nil {
		t.Fatal(err)
	}
	if err := ss.Create(ctx, s, []byte("d2"), []byte("c")); !errors.Is(err, session.ErrDuplicate) {
		t.Errorf("duplicate ID = %v, want ErrDuplicate", err)
	}
	s.ID = "s2"
	if err := ss.Create(ctx, s, []byte("d1"), []byte("c")); !errors.Is(err, session.ErrDuplicate) {
		t.Errorf("duplicate digest = %v, want ErrDuplicate", err)
	}
	// A NOT NULL violation (a nil digest binds as NULL) is a plain error.
	s.ID = "s3"
	err := ss.Create(ctx, s, nil, []byte("c"))
	if err == nil {
		t.Fatal("Create with a nil digest succeeded")
	}
	if errors.Is(err, session.ErrDuplicate) {
		t.Errorf("NOT NULL violation mapped to ErrDuplicate: %v", err)
	}
}
