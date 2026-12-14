package session_test

import (
	"context"
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/auth/session"
)

// notifyingStore revokes everything of alice, as a concurrent call
// would, while a session is being written.
type notifyingStore struct {
	*session.MemoryStore
	revs *session.Revocations
}

func (s notifyingStore) Create(ctx context.Context, ss session.Session, d, c []byte) error {
	if err := s.MemoryStore.Create(ctx, ss, d, c); err != nil {
		return err
	}
	s.revs.Notify(session.Revocation{UserID: "alice"})
	return nil
}

// TestWatchSeesRevocationDuringWrite checks that the generation of a new
// session is read before the store write, so a revocation that lands
// during the write signals the stream.
func TestWatchSeesRevocationDuringWrite(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"create", "rotate"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			revs := session.NewRevocations()
			m, err := session.NewManager(notifyingStore{session.NewMemoryStore(), revs},
				session.WithClock(newClock().Now), session.WithRevocations(revs))
			if err != nil {
				t.Fatal(err)
			}
			tok, s, err := m.Create(t.Context(), session.CreateInput{UserID: "alice"})
			if err != nil {
				t.Fatal(err)
			}
			if name == "rotate" {
				if tok, s, err = m.Rotate(t.Context(), tok, session.RotateInput{}); err != nil {
					t.Fatal(err)
				}
			}
			_ = tok
			w := m.Watch(s)
			defer w.Close()
			if !signaled(w) {
				t.Error("watch of a session written during a revocation did not fire")
			}
		})
	}
}

// TestScopeDroppedByStoreIsRefused checks that a store without
// ScopeStore never silently loses a scope.
func TestScopeDroppedByStoreIsRefused(t *testing.T) {
	t.Parallel()
	m, err := session.NewManager(plainOnly{session.NewMemoryStore()}, session.WithClock(newClock().Now))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if _, _, err := m.Create(ctx, session.CreateInput{UserID: "a", Scope: "x"}); !errors.Is(err, session.ErrScopeUnsupported) {
		t.Errorf("Create with scope = %v, want ErrScopeUnsupported", err)
	}
	tok, _, err := m.Create(ctx, session.CreateInput{UserID: "a"})
	if err != nil {
		t.Fatalf("Create without scope: %v", err)
	}
	if _, _, err := m.Rotate(ctx, tok, session.RotateInput{Scope: "x"}); !errors.Is(err, session.ErrScopeUnsupported) {
		t.Errorf("Rotate with scope = %v, want ErrScopeUnsupported", err)
	}
	if _, err := m.Validate(ctx, tok); err != nil {
		t.Errorf("old session after refused Rotate: %v, want still valid", err)
	}
	if _, _, err := m.Rotate(ctx, tok, session.RotateInput{}); err != nil {
		t.Errorf("Rotate without scope: %v", err)
	}
}

func TestMemoryStoreRevokeScopeEmpty(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	tok, _ := e.create(t, session.CreateInput{})
	if _, err := e.st.RevokeScope(t.Context(), "", "x", t0); !errors.Is(err, session.ErrInvalidInput) {
		t.Errorf("RevokeScope(\"\") = %v, want ErrInvalidInput", err)
	}
	if _, err := e.m.Validate(t.Context(), tok); err != nil {
		t.Errorf("unscoped session revoked: %v", err)
	}
}

// TestAuditAfterCommitSurvivesCancel checks that the audit hook of a
// deferred event gets a ctx that the caller's cancellation does not end.
func TestAuditAfterCommitSurvivesCancel(t *testing.T) {
	t.Parallel()
	got := errors.New("hook not run")
	e := newEnv(t)
	m, err := session.NewManager(e.st, session.WithClock(e.clock.Now),
		session.WithAudit(func(ctx context.Context, ev session.Event) {
			if ev.Type == session.EventRotated {
				got = ctx.Err()
			}
		}))
	if err != nil {
		t.Fatal(err)
	}
	tok, _, err := m.Create(t.Context(), session.CreateInput{UserID: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	tx := &fakeTx{}
	if _, _, err := m.RotateTx(ctx, tx, tok, session.RotateInput{}); err != nil {
		t.Fatal(err)
	}
	cancel()
	tx.commit()
	if got != nil {
		t.Errorf("audit ctx.Err() after commit = %v, want nil", got)
	}
}
