package token_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/token"
)

// txOnlyStore fails Get, and fails GetTx when called with another querier than
// q, so that a test passes only when every read goes through q. It fails GetTx
// for failID and reports any write made while frozen.
type txOnlyStore struct {
	*noWriteStore
	q      token.Querier
	failID string
}

func (s *txOnlyStore) Get(context.Context, string) (token.Record[testScope], error) {
	s.t.Error("Get called outside the transaction")
	return token.Record[testScope]{}, errTest
}

func (s *txOnlyStore) GetTx(ctx context.Context, q token.Querier, id string) (token.Record[testScope], error) {
	if q != s.q {
		s.t.Error("GetTx called with another querier")
	}
	if id == s.failID {
		return token.Record[testScope]{}, errTest
	}
	return s.MemoryStore.GetTx(ctx, q, id)
}

func (s *txOnlyStore) InsertTx(ctx context.Context, q token.Querier, r token.Record[testScope], d []byte) error {
	s.write("InsertTx")
	return s.MemoryStore.InsertTx(ctx, q, r, d)
}

func (s *txOnlyStore) RevokeTx(ctx context.Context, q token.Querier, id string, at time.Time) error {
	s.write("RevokeTx")
	return s.MemoryStore.RevokeTx(ctx, q, id, at)
}

func newTxOnlyStore(t *testing.T) *txOnlyStore {
	t.Helper()
	return &txOnlyStore{
		noWriteStore: &noWriteStore{MemoryStore: token.NewMemoryStore[testScope](), t: t},
		q:            &struct{ token.Querier }{},
	}
}

func TestValidateIDTx(t *testing.T) {
	t.Parallel()
	start := newClock().Now()
	chain := []token.Record[testScope]{
		{ID: "root", OwnerID: "alice", CreatedAt: start},
		{ID: "mid", ParentID: "root", OwnerID: "alice", CreatedAt: start},
		{ID: "leaf", ParentID: "mid", OwnerID: "alice", CreatedAt: start},
	}
	with := func(i int, change func(*token.Record[testScope])) []token.Record[testScope] {
		recs := append([]token.Record[testScope](nil), chain...)
		change(&recs[i])
		return recs
	}
	revoke := func(r *token.Record[testScope]) { r.RevokedAt = start }
	errDisabled := errors.New("disabled")
	tests := []struct {
		name     string
		records  []token.Record[testScope]
		id       string
		ownerErr error
		wantErr  error
	}{
		{name: "active", records: chain, id: "leaf"},
		{name: "revoked", records: with(2, revoke), id: "leaf", wantErr: token.ErrInvalid},
		{name: "expired", records: with(2, func(r *token.Record[testScope]) { r.ExpiresAt = start }), id: "leaf", wantErr: token.ErrInvalid},
		{name: "revoked parent", records: with(1, revoke), id: "leaf", wantErr: token.ErrInvalid},
		{name: "revoked grandparent", records: with(0, revoke), id: "leaf", wantErr: token.ErrInvalid},
		{name: "missing ancestor", records: chain[1:], id: "leaf", wantErr: token.ErrInvalid},
		{name: "owner refused", records: chain, id: "leaf", ownerErr: errDisabled, wantErr: token.ErrInvalid},
		{name: "unknown", records: chain, id: "nope", wantErr: token.ErrInvalid},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			st := newTxOnlyStore(t)
			for _, r := range tt.records {
				if err := st.Insert(t.Context(), r, nil); err != nil {
					t.Fatal(err)
				}
			}
			st.frozen = true
			clk, audit := newClock(), &auditLog{}
			m, err := token.NewManager(testFormat, token.Store[testScope](st),
				token.WithClock(clk.Now), token.WithAudit(audit.hook),
				token.WithOwnerCheck(func(context.Context, string) error { return tt.ownerErr }))
			if err != nil {
				t.Fatal(err)
			}
			got, err := m.ValidateIDTx(t.Context(), st.q, tt.id)
			if err != tt.wantErr { //nolint:errorlint // ErrInvalid is returned unwrapped by contract
				t.Errorf("ValidateIDTx = %v, want exactly %v", err, tt.wantErr)
			}
			wantID := tt.id
			if tt.wantErr != nil {
				wantID = ""
			}
			if got.ID != wantID {
				t.Errorf("ValidateIDTx returned the record %q, want %q", got.ID, wantID)
			}
			if len(audit.events) != 0 {
				t.Errorf("events = %+v, want none", audit.events)
			}
		})
	}
}

func TestValidateIDTxStoreErrors(t *testing.T) {
	t.Parallel()
	for _, failID := range []string{"child", "root"} {
		t.Run(failID, func(t *testing.T) {
			t.Parallel()
			st := newTxOnlyStore(t)
			st.failID = failID
			for _, r := range []token.Record[testScope]{{ID: "root"}, {ID: "child", ParentID: "root"}} {
				if err := st.Insert(t.Context(), r, nil); err != nil {
					t.Fatal(err)
				}
			}
			m, err := token.NewManager(testFormat, token.Store[testScope](st))
			if err != nil {
				t.Fatal(err)
			}
			_, err = m.ValidateIDTx(t.Context(), st.q, "child")
			if !errors.Is(err, errTest) || errors.Is(err, token.ErrInvalid) {
				t.Errorf("ValidateIDTx = %v, want the store error, not ErrInvalid", err)
			}
		})
	}
}

func TestValidateIDTxUnsupported(t *testing.T) {
	t.Parallel()
	m, err := token.NewManager(testFormat, token.Store[testScope](plainStore{token.NewMemoryStore[testScope]()}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.ValidateIDTx(t.Context(), nil, "x"); !errors.Is(err, token.ErrTxUnsupported) {
		t.Errorf("ValidateIDTx = %v, want ErrTxUnsupported", err)
	}
}
