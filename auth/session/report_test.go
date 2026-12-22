package session_test

import (
	"context"
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/auth/session"
)

func TestRevokeIDReport(t *testing.T) {
	t.Parallel()
	type call func(ctx context.Context, m *session.Manager, userID, id string) (bool, error)
	cases := []struct {
		name string
		call call
	}{
		{"plain", func(ctx context.Context, m *session.Manager, userID, id string) (bool, error) {
			return m.RevokeIDReport(ctx, userID, id, "")
		}},
		{"tx", func(ctx context.Context, m *session.Manager, userID, id string) (bool, error) {
			return m.RevokeIDReportTx(ctx, nil, userID, id, "")
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			revs := session.NewRevocations()
			e := newEnv(t, session.WithRevocations(revs))
			ctx := t.Context()
			_, s := e.create(t, session.CreateInput{})

			if got, err := c.call(ctx, e.m, "bob", s.ID); got || !errors.Is(err, session.ErrNotFound) {
				t.Errorf("another user's = %v, %v, want false, ErrNotFound", got, err)
			}
			if got, err := c.call(ctx, e.m, "alice", s.ID); !got || err != nil {
				t.Fatalf("first = %v, %v, want true, nil", got, err)
			}
			if ev := e.audit.last(); ev.Type != session.EventRevoked || ev.SessionID != s.ID || ev.Detail != session.ReasonLogout {
				t.Errorf("event = %+v", ev)
			}
			events, gen := len(e.audit.events), revs.Generation()
			if got, err := c.call(ctx, e.m, "alice", s.ID); got || err != nil {
				t.Errorf("second = %v, %v, want false, nil", got, err)
			}
			if len(e.audit.events) != events || revs.Generation() != gen {
				t.Error("a call that revoked nothing audited or signaled")
			}
		})
	}
}

// onlyStore hides every optional interface of its store.
type onlyStore struct{ session.Store }

// onlyTxStore keeps only TxStore.
type onlyTxStore struct{ session.TxStore }

func TestRevokeIDReportUnsupported(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		st          session.Store
		plain, inTx error
	}{
		{"store", onlyStore{session.NewMemoryStore()}, session.ErrReportUnsupported, session.ErrTxUnsupported},
		{"tx store", onlyTxStore{session.NewMemoryStore()}, session.ErrReportUnsupported, session.ErrReportUnsupported},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			m, err := session.NewManager(c.st)
			if err != nil {
				t.Fatal(err)
			}
			if got, err := m.RevokeIDReport(t.Context(), "alice", "x", ""); got || !errors.Is(err, c.plain) {
				t.Errorf("RevokeIDReport = %v, %v, want false, %v", got, err, c.plain)
			}
			if got, err := m.RevokeIDReportTx(t.Context(), nil, "alice", "x", ""); got || !errors.Is(err, c.inTx) {
				t.Errorf("RevokeIDReportTx = %v, %v, want false, %v", got, err, c.inTx)
			}
		})
	}
}
