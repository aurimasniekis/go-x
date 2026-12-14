package auditchain_test

import (
	"context"
	"testing"
	"time"

	_ "modernc.org/sqlite" // the SQLite driver sqlitedb opens by default

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/keyring"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

// epoch is the fixed time of the test clock.
var epoch = time.Date(2030, time.January, 2, 3, 4, 5, 0, time.UTC)

// newKeyring returns a keyring with an "audit" purpose and its sealer.
func newKeyring(t *testing.T) auditchain.Sealer {
	t.Helper()
	w, err := keyring.NewLocalWrapper(keyring.GenerateKEK())
	if err != nil {
		t.Fatal(err)
	}
	kr, err := keyring.Load(t.Context(), keyring.NewMemoryStore(), w, []keyring.Purpose{"audit"})
	if err != nil {
		t.Fatal(err)
	}
	return kr.Sealer("audit")
}

// newDB opens a throwaway database.
func newDB(t *testing.T) *sqlitedb.DB {
	t.Helper()
	return sqlitetest.Open(t)
}

// newStore opens a throwaway database and a Store over it.
func newStore(t *testing.T, opts ...auditchain.Option) (*auditchain.Store, *sqlitedb.DB) {
	t.Helper()
	db := newDB(t)
	s, err := auditchain.New(t.Context(), db, append([]auditchain.Option{auditchain.WithClock(func() time.Time { return epoch })}, opts...)...)
	if err != nil {
		t.Fatal(err)
	}
	return s, db
}

// event returns a small event at epoch plus i hours.
func event(i int) audit.Event {
	return audit.Event{
		ID:      "evt-" + string(rune('a'+i)),
		Time:    epoch.Add(time.Duration(i) * time.Hour),
		Action:  "thing.change",
		Outcome: audit.OutcomeSuccess,
		Actor:   audit.Actor{Kind: audit.KindUser, ID: "u1"},
		Target:  audit.Target{Kind: "thing", ID: "t1"},
		Details: map[string]any{"secret": "hunter2", "n": i},
	}
}

// fill writes n events and returns the store and database.
func fill(t *testing.T, n int, opts ...auditchain.Option) (*auditchain.Store, *sqlitedb.DB) {
	t.Helper()
	s, db := newStore(t, opts...)
	for i := range n {
		if err := s.Write(t.Context(), event(i)); err != nil {
			t.Fatal(err)
		}
	}
	return s, db
}

func exec(t *testing.T, db *sqlitedb.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Write().ExecContext(t.Context(), query, args...); err != nil {
		t.Fatalf("%s: %v", query, err)
	}
}

func verify(t *testing.T, s *auditchain.Store) auditchain.Result {
	t.Helper()
	res, err := s.Verify(context.Background())
	if err != nil {
		t.Fatalf("Verify: %v", err)
	}
	return res
}
