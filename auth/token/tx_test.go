package token_test

import (
	"context"
	"errors"
	"net/netip"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auth/token"
)

// plainStore hides the TxStore methods of a store.
type plainStore struct{ token.Store[testScope] }

func TestPurposeTokens(t *testing.T) {
	t.Parallel()
	long := strings.Repeat("x", token.MaxPurposeLen+1)
	tests := []struct {
		name    string
		in      token.IssueInput[testScope]
		wantErr error
	}{
		{"ok", token.IssueInput[testScope]{OwnerID: "u", Purpose: "verify", TTL: time.Hour}, nil},
		{"never expires", token.IssueInput[testScope]{OwnerID: "u", Purpose: "verify", NeverExpires: true}, nil},
		{"missing", token.IssueInput[testScope]{OwnerID: "u"}, token.ErrInvalidPurpose},
		{"too long", token.IssueInput[testScope]{OwnerID: "u", Purpose: long}, token.ErrInvalidPurpose},
		{"not utf8", token.IssueInput[testScope]{OwnerID: "u", Purpose: "\xff"}, token.ErrInvalidPurpose},
		{"bad ttl", token.IssueInput[testScope]{OwnerID: "u", Purpose: "p", TTL: time.Second}, token.ErrInvalidTTL},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t, token.WithNeverExpires(true))
			rec, err := e.m.IssuePurpose(t.Context(), tc.in)
			if !errors.Is(err, tc.wantErr) {
				t.Fatalf("IssuePurpose = %v, want %v", err, tc.wantErr)
			}
			if err != nil {
				return
			}
			if rec.Hint != "" || rec.Purpose != tc.in.Purpose || rec.ID == "" {
				t.Errorf("record = %+v", rec)
			}
			got, err := e.m.FindPurpose(t.Context(), "u", tc.in.Purpose)
			if err != nil || got.ID != rec.ID {
				t.Errorf("FindPurpose = %+v, %v", got, err)
			}
		})
	}
}

func TestFindPurpose(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	if _, err := e.m.FindPurpose(ctx, "u", ""); !errors.Is(err, token.ErrInvalidPurpose) {
		t.Errorf("FindPurpose(empty) = %v, want ErrInvalidPurpose", err)
	}
	if _, err := e.m.FindPurpose(ctx, "u", "p"); !errors.Is(err, token.ErrNotFound) {
		t.Errorf("FindPurpose(none) = %v, want ErrNotFound", err)
	}
	old, err := e.m.IssuePurpose(ctx, token.IssueInput[testScope]{OwnerID: "u", Purpose: "p", TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	e.clock.Advance(time.Second)
	newer, err := e.m.IssuePurpose(ctx, token.IssueInput[testScope]{OwnerID: "u", Purpose: "p", TTL: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := e.m.FindPurpose(ctx, "", "p"); got.ID != newer.ID {
		t.Errorf("FindPurpose = %s, want the newest %s", got.ID, newer.ID)
	}
	if err := e.m.Revoke(ctx, newer.ID); err != nil {
		t.Fatal(err)
	}
	if got, _ := e.m.FindPurpose(ctx, "u", "p"); got.ID != old.ID {
		t.Errorf("after revoking the newest, FindPurpose = %s, want %s", got.ID, old.ID)
	}
	e.clock.Advance(2 * time.Hour)
	if _, err := e.m.FindPurpose(ctx, "u", "p"); !errors.Is(err, token.ErrNotFound) {
		t.Errorf("FindPurpose(expired) = %v, want ErrNotFound", err)
	}
}

func TestTxOnPlainStore(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	m, err := token.NewManager(testFormat, token.Store[testScope](plainStore{e.store}))
	if err != nil {
		t.Fatal(err)
	}
	in := token.IssueInput[testScope]{OwnerID: "u", Purpose: "p"}
	_, _, e1 := m.IssueTx(t.Context(), nil, in)
	_, e2 := m.IssuePurposeTx(t.Context(), nil, in)
	_, e3 := m.FindPurposeTx(t.Context(), nil, "u", "p")
	e4 := m.RevokeTx(t.Context(), nil, "x")
	for i, err := range []error{e1, e2, e3, e4} {
		if !errors.Is(err, token.ErrTxUnsupported) {
			t.Errorf("call %d = %v, want ErrTxUnsupported", i, err)
		}
	}
}

func TestTxAudit(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	_, rec, err := e.m.IssueTx(ctx, nil, token.IssueInput[testScope]{OwnerID: "u", Purpose: "api"})
	if err != nil {
		t.Fatal(err)
	}
	if ev := e.audit.last(t); ev.Type != token.EventIssued || ev.TokenID != rec.ID {
		t.Errorf("event = %+v", ev)
	}
	if err := e.m.RevokeTx(ctx, nil, rec.ID); err != nil {
		t.Fatal(err)
	}
	if ev := e.audit.last(t); ev.Type != token.EventRevoked {
		t.Errorf("event = %+v", ev)
	}
	if _, err := e.m.FindPurposeTx(ctx, nil, "u", "api"); !errors.Is(err, token.ErrNotFound) {
		t.Errorf("FindPurposeTx(revoked) = %v", err)
	}
}

// purposeFailStore fails the calls the manager makes when listing or inserting.
type purposeFailStore struct {
	token.Store[testScope]
	listErr, insertErr error
}

func (f purposeFailStore) List(ctx context.Context, fl token.Filter) ([]token.Record[testScope], error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return f.Store.List(ctx, fl)
}

func (f purposeFailStore) Insert(ctx context.Context, r token.Record[testScope], d []byte) error {
	if f.insertErr != nil {
		return f.insertErr
	}
	return f.Store.Insert(ctx, r, d)
}

func TestPurposeStoreErrors(t *testing.T) {
	t.Parallel()
	m, err := token.NewManager(testFormat, token.Store[testScope](purposeFailStore{
		Store: token.NewMemoryStore[testScope](), listErr: errTest, insertErr: errTest,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.FindPurpose(t.Context(), "u", "p"); !errors.Is(err, errTest) {
		t.Errorf("FindPurpose = %v, want the store error", err)
	}
	if _, err := m.IssuePurpose(t.Context(), token.IssueInput[testScope]{Purpose: "p"}); !errors.Is(err, errTest) {
		t.Errorf("IssuePurpose = %v, want the store error", err)
	}
}

func TestIssueTxUnderParent(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	ctx := t.Context()
	_, parent, err := e.m.IssueTx(ctx, nil, token.IssueInput[testScope]{OwnerID: "u", Scope: testScope{Role: "r"}})
	if err != nil {
		t.Fatal(err)
	}
	_, child, err := e.m.IssueTx(ctx, nil, token.IssueInput[testScope]{ParentID: parent.ID, Scope: testScope{Role: "r"}})
	if err != nil || child.OwnerID != "u" {
		t.Fatalf("IssueTx(child) = %+v, %v", child, err)
	}
	got, err := e.m.FindPurposeTx(ctx, nil, "u", "none")
	if !errors.Is(err, token.ErrNotFound) {
		t.Errorf("FindPurposeTx = %+v, %v", got, err)
	}
	if rec, err := e.store.GetTx(ctx, nil, child.ID); err != nil || rec.ParentID != parent.ID {
		t.Errorf("GetTx = %+v, %v", rec, err)
	}
}

// ignoreFilterStore drops Filter.Purpose, like a store written before the field existed.
type ignoreFilterStore struct{ token.Store[testScope] }

func (f ignoreFilterStore) List(ctx context.Context, fl token.Filter) ([]token.Record[testScope], error) {
	fl.Purpose = ""
	return f.Store.List(ctx, fl)
}

func TestFindPurposeIgnoredFilter(t *testing.T) {
	t.Parallel()
	st := token.NewMemoryStore[testScope]()
	m, err := token.NewManager(testFormat, token.Store[testScope](ignoreFilterStore{st}), token.WithNeverExpires(true))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if _, err := m.IssuePurpose(ctx, token.IssueInput[testScope]{OwnerID: "o", Purpose: "verify", NeverExpires: true, Scope: testScope{Role: "low"}}); err != nil {
		t.Fatal(err)
	}
	if _, err := m.IssuePurpose(ctx, token.IssueInput[testScope]{OwnerID: "o2", Purpose: "verify", NeverExpires: true}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := m.Issue(ctx, token.IssueInput[testScope]{OwnerID: "o", NeverExpires: true, Scope: testScope{Role: "admin"}}); err != nil {
		t.Fatal(err)
	}
	got, err := m.FindPurpose(ctx, "o", "verify")
	if err != nil || got.Purpose != "verify" || got.OwnerID != "o" || got.Scope.Role != "low" {
		t.Errorf("FindPurpose = %+v, %v", got, err)
	}
	if _, err := m.FindPurpose(ctx, "o", "other"); !errors.Is(err, token.ErrNotFound) {
		t.Errorf("FindPurpose(other) = %v, want ErrNotFound", err)
	}
}

func TestFindPurposeChecks(t *testing.T) {
	t.Parallel()
	var banned atomic.Bool
	e := newEnv(t, token.WithNeverExpires(true), token.WithOwnerCheck(func(_ context.Context, o string) error {
		if o == "banned" && banned.Load() {
			return errTest
		}
		return nil
	}))
	ctx := t.Context()
	_, parent := e.issue(t, token.IssueInput[testScope]{OwnerID: "o"})
	child, err := e.m.IssuePurpose(ctx, token.IssueInput[testScope]{OwnerID: "o", Purpose: "p", ParentID: parent.ID})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := e.m.FindPurpose(ctx, "o", "p"); err != nil || got.ID != child.ID {
		t.Fatalf("FindPurpose = %+v, %v", got, err)
	}
	// Revoke the parent without the cascade, as a racing transaction could leave it.
	if err := e.store.Revoke(ctx, parent.ID, e.clock.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.m.FindPurpose(ctx, "o", "p"); !errors.Is(err, token.ErrNotFound) {
		t.Errorf("FindPurpose(revoked ancestor) = %v, want ErrNotFound", err)
	}
	if _, err := e.m.IssuePurpose(ctx, token.IssueInput[testScope]{OwnerID: "banned", Purpose: "p"}); err != nil {
		t.Fatal(err)
	}
	banned.Store(true)
	if _, err := e.m.FindPurpose(ctx, "banned", "p"); !errors.Is(err, token.ErrNotFound) {
		t.Errorf("FindPurpose(refused owner) = %v, want ErrNotFound", err)
	}
}

// emptyHasher returns empty digests.
type emptyHasher struct{}

func (emptyHasher) Digest(string) ([]byte, error)    { return nil, nil }
func (emptyHasher) Digests(string) ([][]byte, error) { return [][]byte{{}}, nil }

// emptyKeyStore looks up the empty digest like a store keeping hex(digest) in a column.
type emptyKeyStore struct{ token.Store[testScope] }

func (s emptyKeyStore) ByDigest(ctx context.Context, d []byte) (token.Record[testScope], error) {
	if len(d) == 0 {
		recs, _ := s.List(ctx, token.Filter{})
		for _, r := range recs {
			if r.Purpose != "" {
				return r, nil
			}
		}
	}
	return s.Store.ByDigest(ctx, d)
}

func TestEmptyDigestRefused(t *testing.T) {
	t.Parallel()
	st := emptyKeyStore{token.NewMemoryStore[testScope]()}
	m, err := token.NewManager(testFormat, token.Store[testScope](st), token.WithHasher(emptyHasher{}), token.WithNeverExpires(true))
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	if _, _, err := m.Issue(ctx, token.IssueInput[testScope]{OwnerID: "o"}); err == nil {
		t.Error("Issue with an empty digest succeeded")
	}
	if _, err := m.IssuePurpose(ctx, token.IssueInput[testScope]{OwnerID: "o", Purpose: "p"}); err != nil {
		t.Fatal(err)
	}
	raw, err := testFormat.New(nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := m.Authenticate(ctx, raw, netip.Addr{}); !errors.Is(err, token.ErrInvalid) {
		t.Errorf("Authenticate = %v, want ErrInvalid", err)
	}
}
