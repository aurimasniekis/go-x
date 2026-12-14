package session_test

import (
	"database/sql"
	"errors"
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

func TestTxUnsupported(t *testing.T) {
	t.Parallel()
	m, err := session.NewManager(plainOnly{session.NewMemoryStore()})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	var tx *fakeTx
	calls := map[string]error{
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
