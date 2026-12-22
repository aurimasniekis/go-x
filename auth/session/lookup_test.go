package session_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/session"
)

func TestValidateID(t *testing.T) {
	t.Parallel()
	broken := errors.New("broken")
	tests := []struct {
		name    string
		check   error // returned by the WithCheck function
		change  func(t *testing.T, e *env, token string)
		id      string // empty: the session's own
		noID    bool
		wantErr error
		reason  session.Reason
	}{
		{name: "live"},
		{name: "refused by check", check: session.ErrUnauthorized, wantErr: session.ErrUnauthorized, reason: session.ReasonCheck},
		{name: "check failed", check: broken, wantErr: broken},
		{name: "unknown", id: "ses_nope", wantErr: session.ErrUnauthorized, reason: session.ReasonUnknown},
		{name: "empty", noID: true, wantErr: session.ErrUnauthorized, reason: session.ReasonUnknown},
		{name: "revoked", change: func(t *testing.T, e *env, token string) {
			t.Helper()
			if err := e.m.Revoke(t.Context(), token, ""); err != nil {
				t.Fatalf("Revoke: %v", err)
			}
		}, wantErr: session.ErrUnauthorized, reason: session.ReasonRevoked},
		{name: "idle", change: func(_ *testing.T, e *env, _ string) { e.clock.Advance(session.DefaultIdle) }, wantErr: session.ErrUnauthorized, reason: session.ReasonIdle},
		{name: "expired", change: func(_ *testing.T, e *env, _ string) { e.clock.Advance(session.DefaultAbsolute) }, wantErr: session.ErrUnauthorized, reason: session.ReasonExpired},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, session.WithCheck(func(context.Context, session.Session) error { return tt.check }))
			token, created := e.create(t, session.CreateInput{})
			if tt.change != nil {
				tt.change(t, e, token)
			}
			e.clock.Advance(2 * time.Minute)
			id := created.ID
			if tt.id != "" || tt.noID {
				id = tt.id
			}
			got, err := e.m.ValidateID(t.Context(), id)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("ValidateID = %v, want %v", err, tt.wantErr)
			}
			if tt.reason != "" && e.audit.last().Reason != tt.reason {
				t.Errorf("reason = %q, want %q", e.audit.last().Reason, tt.reason)
			}
			if err != nil {
				return
			}
			if !sameSession(got, created) { // LastSeenAt too: no use recorded
				t.Errorf("ValidateID = %+v, want %+v", got, created)
			}
			if e.m.CSRFToken(got) != "" {
				t.Error("ValidateID returned a session with a CSRF secret")
			}
		})
	}
}

// idFails is a memory store whose lookup by ID fails.
type idFails struct {
	*session.MemoryStore
	err error
}

func (s idFails) ByID(context.Context, string) (session.Session, error) {
	return session.Session{}, s.err
}

func TestValidateIDStoreErrors(t *testing.T) {
	t.Parallel()
	broken := errors.New("broken")
	for name, tt := range map[string]struct {
		store session.Store
		want  error
	}{
		"unsupported": {bareStore{session.NewMemoryStore()}, session.ErrIDUnsupported},
		"store error": {idFails{session.NewMemoryStore(), broken}, broken},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			m, err := session.NewManager(tt.store)
			if err != nil {
				t.Fatalf("NewManager: %v", err)
			}
			if _, err := m.ValidateID(t.Context(), "ses_x"); !errors.Is(err, tt.want) {
				t.Errorf("ValidateID = %v, want %v", err, tt.want)
			}
		})
	}
}

// A session from ValidateID can be watched for its own revocation.
func TestValidateIDWatch(t *testing.T) {
	t.Parallel()
	e := newEnv(t, session.WithRevocations(session.NewRevocations()))
	token, created := e.create(t, session.CreateInput{})
	s, err := e.m.ValidateID(t.Context(), created.ID)
	if err != nil {
		t.Fatalf("ValidateID: %v", err)
	}
	w := e.m.Watch(s)
	defer w.Close()
	select {
	case <-w.C:
		t.Fatal("watch fired before any revocation")
	default:
	}
	if err := e.m.Revoke(t.Context(), token, ""); err != nil {
		t.Fatalf("Revoke: %v", err)
	}
	select {
	case <-w.C:
	default:
		t.Error("watch did not fire on revocation")
	}
}
