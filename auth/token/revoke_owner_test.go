package token_test

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/token"
)

// fakeTx is the transaction of a txFakeStore: its own copy of the records,
// which replaces nothing unless committed. The embedded Querier is never
// called.
type fakeTx struct {
	token.Querier
	revoked map[string]time.Time
}

// asFakeTx returns q, which is always a *fakeTx in these tests.
func asFakeTx(q token.Querier) *fakeTx {
	tx, ok := q.(*fakeTx)
	if !ok {
		panic("querier is not a *fakeTx")
	}
	return tx
}

// txFakeStore behaves like an SQL store under transactions: the Tx methods
// write to the fakeTx, the plain methods see only what was committed, and
// RevokeTx cascades like Revoke.
type txFakeStore struct{ *token.MemoryStore[testScope] }

func (s txFakeStore) begin() *fakeTx { return &fakeTx{revoked: map[string]time.Time{}} }

func (s txFakeStore) commit(t *testing.T, tx *fakeTx) {
	t.Helper()
	for id, at := range tx.revoked {
		if err := s.Revoke(t.Context(), id, at); err != nil {
			t.Fatal(err)
		}
	}
}

func (s txFakeStore) ListTx(ctx context.Context, q token.Querier, f token.Filter) ([]token.Record[testScope], error) {
	include := f.IncludeRevoked
	f.IncludeRevoked = true
	recs, err := s.List(ctx, f)
	var out []token.Record[testScope]
	for _, r := range recs {
		if at, ok := asFakeTx(q).revoked[r.ID]; ok {
			r.RevokedAt = at
		}
		if include || !r.Revoked() {
			out = append(out, r)
		}
	}
	return out, err
}

func (s txFakeStore) RevokeTx(ctx context.Context, q token.Querier, id string, at time.Time) error {
	tx := asFakeTx(q)
	if _, err := s.Get(ctx, id); err != nil {
		return err
	}
	if _, ok := tx.revoked[id]; !ok {
		tx.revoked[id] = at
	}
	children, err := s.ListTx(ctx, q, token.Filter{ParentID: id})
	for _, c := range children {
		err = errors.Join(err, s.RevokeTx(ctx, q, c.ID, at))
	}
	return err
}

var _ token.Querier = (*sql.Tx)(nil)

// seedOwners issues a tree of three tokens and a secretless one for "a",
// one already revoked token of "a", and one token of "b".
func seedOwners(t *testing.T, m *token.Manager[testScope]) (mine []string, other string) {
	t.Helper()
	issue := func(in token.IssueInput[testScope]) string {
		_, rec, err := m.Issue(t.Context(), in)
		if err != nil {
			t.Fatal(err)
		}
		return rec.ID
	}
	root := issue(token.IssueInput[testScope]{OwnerID: "a"})
	child := issue(token.IssueInput[testScope]{ParentID: root, TTL: time.Hour})
	grandchild := issue(token.IssueInput[testScope]{ParentID: child, TTL: time.Hour})
	purpose, err := m.IssuePurpose(t.Context(), token.IssueInput[testScope]{OwnerID: "a", Purpose: "verify"})
	if err != nil {
		t.Fatal(err)
	}
	if err := m.Revoke(t.Context(), issue(token.IssueInput[testScope]{OwnerID: "a"})); err != nil {
		t.Fatal(err)
	}
	return []string{root, child, grandchild, purpose.ID}, issue(token.IssueInput[testScope]{OwnerID: "b"})
}

func wantRevoked(t *testing.T, m *token.Manager[testScope], want bool, ids ...string) {
	t.Helper()
	for _, id := range ids {
		r, err := m.Get(t.Context(), id)
		if err != nil {
			t.Fatal(err)
		}
		if r.Revoked() != want {
			t.Errorf("%s: revoked = %v, want %v", id, r.Revoked(), want)
		}
	}
}

func TestRevokeOwner(t *testing.T) {
	t.Parallel()
	mem := func() token.Store[testScope] { return token.NewMemoryStore[testScope]() }
	fake := func() token.Store[testScope] { return txFakeStore{token.NewMemoryStore[testScope]()} }
	tests := []struct {
		name  string
		store func() token.Store[testScope]
		// revoke runs the method under test and, for a transaction, commits.
		revoke func(*testing.T, *token.Manager[testScope], token.Store[testScope]) (int64, error)
	}{
		{"memory", mem, func(t *testing.T, m *token.Manager[testScope], _ token.Store[testScope]) (int64, error) {
			t.Helper()
			return m.RevokeOwner(t.Context(), "a")
		}},
		{"memory tx", mem, func(t *testing.T, m *token.Manager[testScope], _ token.Store[testScope]) (int64, error) {
			t.Helper()
			return m.RevokeOwnerTx(t.Context(), nil, "a")
		}},
		{"sql-like tx", fake, func(t *testing.T, m *token.Manager[testScope], st token.Store[testScope]) (int64, error) {
			t.Helper()
			s, ok := st.(txFakeStore)
			if !ok {
				t.Fatalf("store is %T", st)
			}
			tx := s.begin()
			n, err := m.RevokeOwnerTx(t.Context(), tx, "a")
			s.commit(t, tx)
			return n, err
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := tc.store()
			log := &auditLog{}
			m, err := token.NewManager(testFormat, st, token.WithAudit(log.hook))
			if err != nil {
				t.Fatal(err)
			}
			mine, other := seedOwners(t, m)
			before := len(log.events)
			n, err := tc.revoke(t, m, st)
			if err != nil || n != int64(len(mine)) {
				t.Fatalf("first call = %d, %v, want %d", n, err, len(mine))
			}
			wantRevoked(t, m, true, mine...)
			wantRevoked(t, m, false, other)
			events := log.events[before:]
			if len(events) != len(mine) {
				t.Fatalf("events = %+v", events)
			}
			var ids []string
			for _, ev := range events {
				if ev.Type != token.EventRevoked || ev.OwnerID != "a" {
					t.Errorf("event = %+v", ev)
				}
				ids = append(ids, ev.TokenID)
			}
			want := slices.Clone(mine)
			slices.Sort(want)
			slices.Sort(ids)
			if !slices.Equal(ids, want) {
				t.Errorf("event tokens = %v, want %v", ids, want)
			}
			if n, err := tc.revoke(t, m, st); err != nil || n != 0 {
				t.Errorf("second call = %d, %v, want 0", n, err)
			}
		})
	}
}

func TestRevokeOwnerTxRollback(t *testing.T) {
	t.Parallel()
	st := txFakeStore{token.NewMemoryStore[testScope]()}
	m, err := token.NewManager(testFormat, token.Store[testScope](st))
	if err != nil {
		t.Fatal(err)
	}
	mine, other := seedOwners(t, m)
	tx := st.begin()
	if n, err := m.RevokeOwnerTx(t.Context(), tx, "a"); err != nil || n != int64(len(mine)) {
		t.Fatalf("RevokeOwnerTx = %d, %v", n, err)
	}
	// The transaction sees its own writes; dropping it revokes nothing.
	if n, err := m.RevokeOwnerTx(t.Context(), tx, "a"); err != nil || n != 0 {
		t.Errorf("again in the transaction = %d, %v, want 0", n, err)
	}
	wantRevoked(t, m, false, append(mine, other)...)
}

// ownerFailStore injects errors into List and Revoke, and can ignore the
// owner filter.
type ownerFailStore struct {
	token.Store[testScope]
	listErr     error
	revokeErr   func(id string) error
	ignoreOwner bool
}

func (s *ownerFailStore) List(ctx context.Context, f token.Filter) ([]token.Record[testScope], error) {
	if s.listErr != nil {
		return nil, s.listErr
	}
	if s.ignoreOwner {
		f.OwnerID, f.IncludeRevoked = "", true
	}
	return s.Store.List(ctx, f)
}

func (s *ownerFailStore) Revoke(ctx context.Context, id string, at time.Time) error {
	if s.revokeErr != nil {
		if err := s.revokeErr(id); err != nil {
			return err
		}
	}
	return s.Store.Revoke(ctx, id, at)
}

func TestRevokeOwnerStore(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		// arrange breaks the store; second is the ID of the second token.
		arrange func(s *ownerFailStore, second string)
		want    int64
		wantErr error
	}{
		{"ignored filter", func(s *ownerFailStore, _ string) { s.ignoreOwner = true }, 4, nil},
		{"list fails", func(s *ownerFailStore, _ string) { s.listErr = errTest }, 0, errTest},
		{"revoke fails", func(s *ownerFailStore, second string) {
			s.revokeErr = func(id string) error {
				if id == second {
					return errTest
				}
				return nil
			}
		}, 1, errTest},
		{"removed since the list", func(s *ownerFailStore, second string) {
			s.revokeErr = func(id string) error {
				if id == second {
					return token.ErrNotFound
				}
				return nil
			}
		}, 3, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := &ownerFailStore{Store: token.NewMemoryStore[testScope]()}
			m, err := token.NewManager(testFormat, token.Store[testScope](st))
			if err != nil {
				t.Fatal(err)
			}
			mine, other := seedOwners(t, m)
			tc.arrange(st, mine[1])
			n, err := m.RevokeOwner(t.Context(), "a")
			if n != tc.want || !errors.Is(err, tc.wantErr) {
				t.Errorf("RevokeOwner = %d, %v, want %d, %v", n, err, tc.want, tc.wantErr)
			}
			wantRevoked(t, m, false, other)
		})
	}
}

func TestRevokeOwnerRefused(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	_, rec := e.issue(t, token.IssueInput[testScope]{OwnerID: "a"})
	_, ownerless := e.issue(t, token.IssueInput[testScope]{})
	if n, err := e.m.RevokeOwner(t.Context(), ""); n != 0 || !errors.Is(err, token.ErrInvalidOwner) {
		t.Errorf("RevokeOwner(empty) = %d, %v", n, err)
	}
	if n, err := e.m.RevokeOwnerTx(t.Context(), nil, ""); n != 0 || !errors.Is(err, token.ErrInvalidOwner) {
		t.Errorf("RevokeOwnerTx(empty) = %d, %v", n, err)
	}
	wantRevoked(t, e.m, false, rec.ID, ownerless.ID)

	m, err := token.NewManager(testFormat, token.Store[testScope](plainStore{e.store}))
	if err != nil {
		t.Fatal(err)
	}
	if n, err := m.RevokeOwnerTx(t.Context(), nil, "a"); n != 0 || !errors.Is(err, token.ErrTxUnsupported) {
		t.Errorf("RevokeOwnerTx = %d, %v, want ErrTxUnsupported", n, err)
	}
	wantRevoked(t, e.m, false, rec.ID)
}
