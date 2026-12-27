package session_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/session"
)

// fakeTx is a TxQuerier that holds AfterCommit callbacks until commit.
type fakeTx struct {
	session.Querier
	mu   sync.Mutex
	done []func()
}

func (f *fakeTx) AfterCommit(fn func()) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.done = append(f.done, fn)
}

func (f *fakeTx) commit() {
	f.mu.Lock()
	done := f.done
	f.done = nil
	f.mu.Unlock()
	for _, fn := range done {
		fn()
	}
}

// plainOnly hides every optional store interface.
type plainOnly struct{ session.Store }

// signaled reports whether w has a pending signal, without waiting.
func signaled(w *session.StreamWatch) bool {
	select {
	case <-w.C:
		return true
	default:
		return false
	}
}

func TestCreateTx(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tok, s, err := e.m.CreateTx(t.Context(), nil, session.CreateInput{UserID: "alice"})
	if err != nil {
		t.Fatalf("CreateTx: %v", err)
	}
	got, err := e.m.Validate(t.Context(), tok)
	if err != nil || got.ID != s.ID {
		t.Fatalf("Validate = %+v, %v", got, err)
	}
	if ev := e.audit.last(); ev.Type != session.EventCreated {
		t.Errorf("last event = %v, want created", ev.Type)
	}
	if _, _, err := e.m.CreateTx(t.Context(), nil, session.CreateInput{}); !errors.Is(err, session.ErrInvalidInput) {
		t.Errorf("CreateTx without user = %v, want ErrInvalidInput", err)
	}
}

// stagedTx is a transaction of a stagedStore: what is written through it
// stays in its own store until a commit, which these tests never do.
type stagedTx struct {
	session.Querier
	rows *session.MemoryStore
}

// AfterCommit implements [session.TxQuerier]: there is no commit.
func (stagedTx) AfterCommit(func()) {}

// stagedStore reads and writes a stagedTx's rows in the Tx methods used
// here, so that the transaction's writes are not seen outside it.
type stagedStore struct{ *session.MemoryStore }

func (stagedStore) CreateTx(ctx context.Context, q session.Querier, s session.Session, digest, csrfSecret []byte) error {
	rows, err := staged(q)
	if err != nil {
		return err
	}
	return rows.Create(ctx, s, digest, csrfSecret)
}

func (stagedStore) ByDigestTx(ctx context.Context, q session.Querier, digest []byte) (session.Session, []byte, error) {
	rows, err := staged(q)
	if err != nil {
		return session.Session{}, nil, err
	}
	return rows.ByDigest(ctx, digest)
}

func (stagedStore) RevokeTx(ctx context.Context, q session.Querier, digest []byte, reason string, at time.Time) error {
	rows, err := staged(q)
	if err != nil {
		return err
	}
	return rows.Revoke(ctx, digest, reason, at)
}

// staged returns the rows of the stagedTx q.
func staged(q session.Querier) (*session.MemoryStore, error) {
	tx, ok := q.(stagedTx)
	if !ok {
		return nil, fmt.Errorf("querier %T is not a stagedTx", q)
	}
	return tx.rows, nil
}

// failingLookup is a store whose lookup in a transaction fails.
type failingLookup struct {
	*session.MemoryStore
	err error
}

func (f failingLookup) ByDigestTx(context.Context, session.Querier, []byte) (session.Session, []byte, error) {
	return session.Session{}, nil, f.err
}

func TestValidateTx(t *testing.T) {
	t.Parallel()
	errCheck := errors.New("check failed")
	tests := []struct {
		name string
		// check is the function of WithCheck.
		check func(context.Context, session.Session) error
		// prepare changes the session or the clock and returns the token.
		prepare func(t *testing.T, e *env, token string) string
		want    error
	}{
		{name: "live"},
		{name: "revoked", want: session.ErrUnauthorized, prepare: func(t *testing.T, e *env, token string) string {
			t.Helper()
			if err := e.m.Revoke(t.Context(), token, ""); err != nil {
				t.Fatal(err)
			}
			return token
		}},
		{name: "idle", want: session.ErrUnauthorized, prepare: func(_ *testing.T, e *env, token string) string {
			e.clock.Advance(session.DefaultIdle)
			return token
		}},
		{name: "past absolute lifetime", want: session.ErrUnauthorized, prepare: func(_ *testing.T, e *env, token string) string {
			e.clock.Advance(session.DefaultAbsolute)
			return token
		}},
		{name: "malformed", want: session.ErrUnauthorized, prepare: func(*testing.T, *env, string) string {
			return "not a token"
		}},
		{name: "unknown", want: session.ErrUnauthorized, prepare: func(_ *testing.T, _ *env, token string) string {
			if token[0] == 'A' {
				return "B" + token[1:]
			}
			return "A" + token[1:]
		}},
		{
			name: "refused by check", want: session.ErrUnauthorized,
			check: func(context.Context, session.Session) error { return session.ErrUnauthorized },
		},
		{
			name: "check fails", want: errCheck,
			check: func(context.Context, session.Session) error { return errCheck },
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var opts []session.Option
			if tc.check != nil {
				opts = append(opts, session.WithCheck(tc.check))
			}
			e := newEnv(t, opts...)
			token, s := e.create(t, session.CreateInput{})
			if tc.prepare != nil {
				token = tc.prepare(t, e, token)
			}
			before := len(e.audit.events)

			got, err := e.m.ValidateTx(t.Context(), nil, token)
			if !errors.Is(err, tc.want) {
				t.Fatalf("ValidateTx error = %v, want %v", err, tc.want)
			}
			if tc.want == nil && !sameSession(got, s) {
				t.Errorf("ValidateTx = %+v, want %+v", got, s)
			}
			if tc.want != nil && got.ID != "" {
				t.Errorf("ValidateTx returned session %s with an error", got.ID)
			}
			if n := len(e.audit.events); n != before {
				t.Errorf("ValidateTx emitted %d audit events", n-before)
			}
			// Validate agrees, and still reports a refusal.
			if _, err := e.m.Validate(t.Context(), token); !errors.Is(err, tc.want) {
				t.Errorf("Validate error = %v, want %v", err, tc.want)
			}
			if errors.Is(tc.want, session.ErrUnauthorized) && e.audit.last().Type != session.EventRejected {
				t.Errorf("Validate: last event = %v, want rejected", e.audit.last().Type)
			}
		})
	}
}

// Validating in a transaction does not count as use.
func TestValidateTxDoesNotTouch(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	token, s := e.create(t, session.CreateInput{})
	e.clock.Advance(session.DefaultIdle / 2)
	for range 2 {
		got, err := e.m.ValidateTx(t.Context(), nil, token)
		if err != nil || !got.LastSeenAt.Equal(s.LastSeenAt) {
			t.Fatalf("ValidateTx = last seen %v, %v; want %v", got.LastSeenAt, err, s.LastSeenAt)
		}
	}
}

func TestValidateTxSeesTransaction(t *testing.T) {
	t.Parallel()
	m, err := session.NewManager(stagedStore{session.NewMemoryStore()})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	tx := stagedTx{rows: session.NewMemoryStore()}
	token, s, err := m.CreateTx(ctx, tx, session.CreateInput{UserID: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := m.ValidateTx(ctx, tx, token); err != nil || got.ID != s.ID {
		t.Fatalf("created in the transaction: ValidateTx = %q, %v", got.ID, err)
	}
	if _, err := m.Validate(ctx, token); !errors.Is(err, session.ErrUnauthorized) {
		t.Errorf("outside the transaction: Validate = %v, want ErrUnauthorized", err)
	}
	if err := m.RevokeTx(ctx, tx, token, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := m.ValidateTx(ctx, tx, token); !errors.Is(err, session.ErrUnauthorized) {
		t.Errorf("revoked in the transaction: ValidateTx = %v, want ErrUnauthorized", err)
	}
}

func TestValidateTxLookupError(t *testing.T) {
	t.Parallel()
	errStore := errors.New("store down")
	st := session.NewMemoryStore()
	m, err := session.NewManager(failingLookup{MemoryStore: st, err: errStore})
	if err != nil {
		t.Fatal(err)
	}
	token, _, err := m.Create(t.Context(), session.CreateInput{UserID: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.ValidateTx(t.Context(), nil, token); !errors.Is(err, errStore) || errors.Is(err, session.ErrUnauthorized) {
		t.Errorf("ValidateTx = %v, want the store's error", err)
	}
}

// A token stored under an older hasher key is found.
func TestValidateTxOlderKey(t *testing.T) {
	t.Parallel()
	hasher := func(keys ...session.HMACKey) session.Option {
		h, err := session.NewHMAC("d", keys...)
		if err != nil {
			t.Fatal(err)
		}
		return session.WithHasher(h)
	}
	older := session.HMACKey{Version: 1, Secret: make([]byte, session.MinKeyLen)}
	newer := session.HMACKey{Version: 2, Secret: make([]byte, session.MinKeyLen+1)}
	st := session.NewMemoryStore()
	before, err := session.NewManager(st, hasher(older))
	if err != nil {
		t.Fatal(err)
	}
	after, err := session.NewManager(st, hasher(newer, older))
	if err != nil {
		t.Fatal(err)
	}
	token, s, err := before.Create(t.Context(), session.CreateInput{UserID: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := after.ValidateTx(t.Context(), nil, token); err != nil || got.ID != s.ID {
		t.Errorf("ValidateTx = %q, %v", got.ID, err)
	}
}

func TestTxUnsupported(t *testing.T) {
	t.Parallel()
	m, err := session.NewManager(plainOnly{session.NewMemoryStore()})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	var tx *fakeTx
	calls := map[string]error{
		"ValidateTx":   func() error { _, err := m.ValidateTx(ctx, nil, "t"); return err }(),
		"CreateTx":     func() error { _, _, err := m.CreateTx(ctx, nil, session.CreateInput{UserID: "a"}); return err }(),
		"RotateTx":     func() error { _, _, err := m.RotateTx(ctx, tx, "t", session.RotateInput{}); return err }(),
		"RevokeTx":     m.RevokeTx(ctx, tx, "t", ""),
		"RevokeIDTx":   m.RevokeIDTx(ctx, tx, "u", "i", ""),
		"RevokeUserTx": func() error { _, err := m.RevokeUserTx(ctx, tx, "u", "", ""); return err }(),
	}
	for name, err := range calls {
		if !errors.Is(err, session.ErrTxUnsupported) {
			t.Errorf("%s = %v, want ErrTxUnsupported", name, err)
		}
	}
	if _, err := m.RevokeScope(ctx, "s", ""); !errors.Is(err, session.ErrScopeUnsupported) {
		t.Errorf("RevokeScope = %v, want ErrScopeUnsupported", err)
	}
}

func TestRotateTxAfterCommit(t *testing.T) {
	t.Parallel()
	revs := session.NewRevocations()
	e := newEnv(t, session.WithRevocations(revs))
	tok, old := e.create(t, session.CreateInput{})
	w := e.m.Watch(old)
	defer w.Close()
	tx := &fakeTx{}

	newTok, s, err := e.m.RotateTx(t.Context(), tx, tok, session.RotateInput{MFA: true})
	if err != nil {
		t.Fatalf("RotateTx: %v", err)
	}
	if signaled(w) {
		t.Error("watch signaled before commit")
	}
	if ev := e.audit.last(); ev.Type == session.EventRotated {
		t.Error("rotated event emitted before commit")
	}
	tx.commit()
	if !signaled(w) {
		t.Error("watch not signaled after commit")
	}
	if ev := e.audit.last(); ev.Type != session.EventRotated || ev.PreviousID != old.ID || ev.SessionID != s.ID {
		t.Errorf("last event = %+v, want rotated", ev)
	}
	if _, err := e.m.Validate(t.Context(), tok); !errors.Is(err, session.ErrUnauthorized) {
		t.Errorf("old token = %v, want ErrUnauthorized", err)
	}
	if _, err := e.m.Validate(t.Context(), newTok); err != nil {
		t.Errorf("new token: %v", err)
	}
}

// A rolled-back transaction never calls AfterCommit, so nothing is signaled.
func TestRotateTxRollbackSignalsNothing(t *testing.T) {
	t.Parallel()
	revs := session.NewRevocations()
	e := newEnv(t, session.WithRevocations(revs))
	tok, old := e.create(t, session.CreateInput{})
	w := e.m.Watch(old)
	defer w.Close()
	gen := revs.Generation()
	tx := &fakeTx{}
	if _, _, err := e.m.RotateTx(t.Context(), tx, tok, session.RotateInput{}); err != nil {
		t.Fatal(err)
	}
	// Roll back: drop the callbacks.
	if signaled(w) || revs.Generation() != gen {
		t.Error("signal or generation change without commit")
	}
}

func TestRevokeTxVariants(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		do   func(t *testing.T, e *env, tx *fakeTx, tok string, s session.Session)
	}{
		{"RevokeTx", func(t *testing.T, e *env, tx *fakeTx, tok string, _ session.Session) {
			t.Helper()
			if err := e.m.RevokeTx(t.Context(), tx, tok, ""); err != nil {
				t.Fatal(err)
			}
		}},
		{"RevokeIDTx", func(t *testing.T, e *env, tx *fakeTx, _ string, s session.Session) {
			t.Helper()
			if err := e.m.RevokeIDTx(t.Context(), tx, s.UserID, s.ID, ""); err != nil {
				t.Fatal(err)
			}
		}},
		{"RevokeUserTx", func(t *testing.T, e *env, tx *fakeTx, _ string, s session.Session) {
			t.Helper()
			if n, err := e.m.RevokeUserTx(t.Context(), tx, s.UserID, "", ""); err != nil || n != 1 {
				t.Fatalf("= %d, %v", n, err)
			}
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, session.WithRevocations(session.NewRevocations()))
			tok, s := e.create(t, session.CreateInput{})
			w := e.m.Watch(s)
			defer w.Close()
			tx := &fakeTx{}
			tc.do(t, e, tx, tok, s)
			if signaled(w) {
				t.Error("signaled before commit")
			}
			tx.commit()
			if !signaled(w) {
				t.Error("not signaled after commit")
			}
		})
	}
}

func TestNewTxQuerier(t *testing.T) {
	t.Parallel()
	var q session.Querier
	var done []func()
	tq := session.NewTxQuerier(q, func(f func()) { done = append(done, f) })
	ran := false
	tq.AfterCommit(func() { ran = true })
	if ran || len(done) != 1 {
		t.Fatalf("callback ran early or was not registered: ran=%v n=%d", ran, len(done))
	}
	done[0]()
	if !ran {
		t.Error("callback did not run")
	}
	// A nil register function runs at once.
	ran = false
	session.NewTxQuerier(q, nil).AfterCommit(func() { ran = true })
	if !ran {
		t.Error("nil register function did not run the callback")
	}
}

func TestMemoryTxIgnoresQuerier(t *testing.T) {
	t.Parallel()
	st := session.NewMemoryStore()
	ctx := t.Context()
	s := session.Session{ID: "x", UserID: "u", ExpiresAt: t0.Add(time.Hour)}
	var q session.Querier = (*sql.DB)(nil) // never used
	if err := st.CreateTx(ctx, q, s, []byte("d"), []byte("c")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.ByDigestTx(ctx, q, []byte("d")); err != nil {
		t.Fatal(err)
	}
	if err := st.RevokeIDTx(ctx, q, "u", "x", "r", t0); err != nil {
		t.Fatal(err)
	}
	if err := st.RevokeTx(ctx, q, []byte("d"), "r", t0); !errors.Is(err, session.ErrRevoked) {
		t.Errorf("RevokeTx = %v, want ErrRevoked", err)
	}
	if n, err := st.RevokeUserTx(ctx, q, "u", "", "r", t0); err != nil || n != 0 {
		t.Errorf("RevokeUserTx = %d, %v", n, err)
	}
}
