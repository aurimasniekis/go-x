package token_test

import (
	"context"
	"errors"
	"net/netip"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/token"
)

// noWriteStore fails the test on any write, and fails Get for failID.
type noWriteStore struct {
	*token.MemoryStore[testScope]
	t      *testing.T
	frozen bool
	failID string
}

func (s *noWriteStore) Get(ctx context.Context, id string) (token.Record[testScope], error) {
	if id == s.failID {
		return token.Record[testScope]{}, errTest
	}
	return s.MemoryStore.Get(ctx, id)
}

func (s *noWriteStore) Insert(ctx context.Context, r token.Record[testScope], d []byte) error {
	s.write("Insert")
	return s.MemoryStore.Insert(ctx, r, d)
}

func (s *noWriteStore) Touch(ctx context.Context, id string, at time.Time, ip netip.Addr, before time.Time) error {
	s.write("Touch")
	return s.MemoryStore.Touch(ctx, id, at, ip, before)
}

func (s *noWriteStore) Revoke(ctx context.Context, id string, at time.Time) error {
	s.write("Revoke")
	return s.MemoryStore.Revoke(ctx, id, at)
}

func (s *noWriteStore) Update(ctx context.Context, id string, fn func(*token.Record[testScope]) error) error {
	s.write("Update")
	return s.MemoryStore.Update(ctx, id, fn)
}

func (s *noWriteStore) write(call string) {
	if s.frozen {
		s.t.Errorf("store write: %s", call)
	}
}

func TestValidateIDRefusals(t *testing.T) {
	t.Parallel()
	errDisabled := errors.New("disabled")
	tests := []struct {
		name    string
		prepare func(t *testing.T, e env, disabled *bool) string
		reason  token.Reason
		cause   error
	}{
		{"revoked", func(t *testing.T, e env, _ *bool) string {
			t.Helper()
			_, rec := e.issue(t, token.IssueInput[testScope]{OwnerID: "alice"})
			if err := e.m.Revoke(t.Context(), rec.ID); err != nil {
				t.Fatal(err)
			}
			return rec.ID
		}, token.ReasonRevoked, nil},
		{"expired", func(t *testing.T, e env, _ *bool) string {
			t.Helper()
			_, rec := e.issue(t, token.IssueInput[testScope]{OwnerID: "alice", TTL: time.Hour})
			e.clock.Advance(time.Hour)
			return rec.ID
		}, token.ReasonExpired, nil},
		{"revoked ancestor", func(t *testing.T, e env, _ *bool) string {
			t.Helper()
			// The state a racing Issue and Revoke could leave behind.
			at := e.clock.Now()
			for _, r := range []token.Record[testScope]{
				{ID: "root", CreatedAt: at, RevokedAt: at},
				{ID: "mid", ParentID: "root", CreatedAt: at},
				{ID: "leaf", ParentID: "mid", CreatedAt: at},
			} {
				if err := e.store.Insert(t.Context(), r, nil); err != nil {
					t.Fatal(err)
				}
			}
			return "leaf"
		}, token.ReasonRevoked, nil},
		{"owner refused", func(t *testing.T, e env, disabled *bool) string {
			t.Helper()
			_, rec := e.issue(t, token.IssueInput[testScope]{OwnerID: "alice"})
			*disabled = true
			return rec.ID
		}, token.ReasonOwner, errDisabled},
		{"unknown", func(*testing.T, env, *bool) string { return "tok_missing" }, token.ReasonUnknown, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var disabled bool
			e := newEnv(t, token.WithOwnerCheck(func(context.Context, string) error {
				if disabled {
					return errDisabled
				}
				return nil
			}))
			id := tt.prepare(t, e, &disabled)
			got, err := e.m.ValidateID(t.Context(), id)
			if err != token.ErrInvalid { //nolint:errorlint // ErrInvalid is returned unwrapped by contract
				t.Errorf("ValidateID = %v, want exactly ErrInvalid", err)
			}
			if got.ID != "" {
				t.Errorf("ValidateID returned the record %q with a refusal", got.ID)
			}
			ev := e.audit.last(t)
			if ev.Type != token.EventRejected || ev.Reason != tt.reason || !errors.Is(ev.Err, tt.cause) {
				t.Errorf("event = %+v, want rejected %q with cause %v", ev, tt.reason, tt.cause)
			}
			wantID := id
			if tt.reason == token.ReasonUnknown {
				wantID = ""
			}
			if ev.TokenID != wantID {
				t.Errorf("event token ID = %q, want %q", ev.TokenID, wantID)
			}
		})
	}
}

func TestValidateIDRecordsNoUse(t *testing.T) {
	t.Parallel()
	st := &noWriteStore{MemoryStore: token.NewMemoryStore[testScope](), t: t}
	clk, audit := newClock(), &auditLog{}
	m, err := token.NewManager(testFormat, token.Store[testScope](st),
		token.WithClock(clk.Now), token.WithAudit(audit.hook))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	_, parent, err := m.Issue(ctx, token.IssueInput[testScope]{OwnerID: "alice"})
	if err != nil {
		t.Fatal(err)
	}
	_, child, err := m.Issue(ctx, token.IssueInput[testScope]{
		ParentID: parent.ID, TTL: time.Hour, CIDRs: prefixes("192.0.2.0/24"),
	})
	if err != nil {
		t.Fatal(err)
	}
	st.frozen = true
	audit.mu.Lock()
	issued := len(audit.events)
	audit.mu.Unlock()
	clk.Advance(30 * time.Minute)

	got, err := m.ValidateID(ctx, child.ID)
	if err != nil || got.ID != child.ID {
		t.Fatalf("ValidateID = %+v, %v", got, err)
	}
	after, err := m.Get(ctx, child.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !after.LastUsedAt.IsZero() || !after.ExpiresAt.Equal(child.ExpiresAt) {
		t.Errorf("record changed: %+v", after)
	}
	if len(audit.events) != issued {
		t.Errorf("events after success: %+v", audit.events[issued:])
	}
}

func TestValidateIDStoreErrors(t *testing.T) {
	t.Parallel()
	for _, failID := range []string{"child", "root"} {
		t.Run(failID, func(t *testing.T) {
			t.Parallel()
			st := &noWriteStore{MemoryStore: token.NewMemoryStore[testScope](), t: t, failID: failID}
			m, err := token.NewManager(testFormat, token.Store[testScope](st))
			if err != nil {
				t.Fatal(err)
			}
			for _, r := range []token.Record[testScope]{{ID: "root"}, {ID: "child", ParentID: "root"}} {
				if err := st.Insert(t.Context(), r, nil); err != nil {
					t.Fatal(err)
				}
			}
			_, err = m.ValidateID(t.Context(), "child")
			if !errors.Is(err, errTest) || errors.Is(err, token.ErrInvalid) {
				t.Errorf("ValidateID = %v, want the store error, not ErrInvalid", err)
			}
		})
	}
}
