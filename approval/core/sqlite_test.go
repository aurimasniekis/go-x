package approval_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	_ "modernc.org/sqlite"

	"github.com/aurimasniekis/go-x/approval/core"
	"github.com/aurimasniekis/go-x/approval/core/approvaltest"
	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/pubsub"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

func newSQLite(t *testing.T, db *sqlitedb.DB, opts ...approval.StoreOption) *approval.SQLiteStore {
	t.Helper()
	if err := approval.Install(t.Context(), db, opts...); err != nil {
		t.Fatal(err)
	}
	return must[*approval.SQLiteStore](t)(approval.NewSQLiteStore(db, opts...))
}

func openDB(t *testing.T, opts ...sqlitetest.Option) *sqlitedb.DB {
	t.Helper()
	// The limit is generous: the suite runs many writers at once.
	return sqlitetest.Open(t, append([]sqlitetest.Option{sqlitetest.TxMax(5 * time.Second)}, opts...)...)
}

func exec(t *testing.T, db *sqlitedb.DB, query string, args ...any) {
	t.Helper()
	if _, err := db.Write().ExecContext(t.Context(), query, args...); err != nil {
		t.Fatal(err)
	}
}

func TestSQLiteStore(t *testing.T) {
	t.Parallel()
	approvaltest.Run(t, func(t *testing.T) approval.Store {
		t.Helper()
		return newSQLite(t, openDB(t))
	})
}

func TestSQLiteCustomTables(t *testing.T) {
	t.Parallel()
	tables := approval.WithTables(approval.Tables{Requests: "ops_requests", Decisions: "ops_votes"})
	approvaltest.Run(t, func(t *testing.T) approval.Store {
		t.Helper()
		return newSQLite(t, openDB(t), tables)
	})
}

func open(t *testing.T, path string) *sqlitedb.DB {
	t.Helper()
	db := must[*sqlitedb.DB](t)(sqlitedb.Open(t.Context(), path))
	t.Cleanup(func() { _ = db.Close() })
	return db
}

func TestSQLiteReopen(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "approvals.db")
	c := newClock()

	db := open(t, path)
	m := newManager(t, newSQLite(t, db), approval.WithClock(c))
	op := testOp()
	op.Tenant, op.Executor, op.Originator, op.Owner = "acme", "robot", "omar", "olga"
	op.Parameters["big"] = uint64(1<<64 - 1)
	req := approval.Requirement{
		Steps:    []approval.Step{{Approvers: "leads", Count: 1}, {Approvers: "owners", Count: 1}},
		DecideIn: time.Minute, ValidFor: 2 * time.Minute, Uses: 2, Scope: "s",
		AllowSelfApproval: true, ExcludeOriginator: true, ExcludeOwner: true, DistinctApprovers: true, MinGroups: 2,
		Invalidation: approval.InvalidateOnAnyChange, Revision: "r", PolicyDigest: "p", Permission: "x",
		AlsoInvalidate:  []approval.Invalidation{approval.InvalidateOnChange},
		AuditBestEffort: true,
	}
	r := must[approval.Request](t)(m.Request(ctx, op, req))
	must[approval.Request](t)(m.Decide(ctx, r.ID, approval.Vote{Actor: "lena", Approve: true, Comment: "one"}))
	want := must[approval.Request](t)(m.Decide(ctx, r.ID, yes("liam")))
	must[approval.Request](t)(m.Consume(ctx, r.ID, op, req))
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}

	db = open(t, path)
	if err := approval.Verify(ctx, db); err != nil {
		t.Fatal(err)
	}
	m = newManager(t, newSQLite(t, db), approval.WithClock(c))
	got := must[approval.Request](t)(m.Get(ctx, r.ID))
	want.UsesLeft, want.Version = 1, want.Version+1
	// Parameters hold json.Number after a round trip; the digest is the same.
	if digest, err := got.Operation.Digest(); err != nil || digest != want.Digest {
		t.Errorf("digest = %s, %v", digest, err)
	}
	got.Operation.Parameters, want.Operation.Parameters = nil, nil
	if fmt.Sprintf("%+v", got) != fmt.Sprintf("%+v", want) {
		t.Errorf("after reopening:\n%+v\nwant\n%+v", got, want)
	}
	must[approval.Request](t)(m.Consume(ctx, r.ID, op, req))
	if _, err := m.Consume(ctx, r.ID, op, req); !errors.Is(err, approval.ErrUsed) {
		t.Errorf("third use: %v", err)
	}
}

// Two processes that open one file share the single use.
func TestSQLiteTwoHandles(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	path := filepath.Join(t.TempDir(), "approvals.db")
	first := newManager(t, newSQLite(t, open(t, path)))
	second := newManager(t, newSQLite(t, open(t, path)))
	r := must[approval.Request](t)(first.Request(ctx, testOp(), testReq()))
	must[approval.Request](t)(second.Decide(ctx, r.ID, yes("lena")))

	errs := make([]error, 50)
	var wg sync.WaitGroup
	for i := range errs {
		m := first
		if i%2 == 1 {
			m = second
		}
		wg.Go(func() { _, errs[i] = m.Consume(ctx, r.ID, testOp(), testReq()) })
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		switch {
		case err == nil:
			won++
		case !errors.Is(err, approval.ErrUsed):
			t.Error(err)
		}
	}
	if won != 1 {
		t.Errorf("successes = %d, want 1", won)
	}
}

func TestSQLiteSchema(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openDB(t)
	if err := approval.Verify(ctx, db); !errors.Is(err, approval.ErrTableMissing) {
		t.Errorf("empty database: %v", err)
	}
	for range 2 {
		if err := approval.Install(ctx, db); err != nil {
			t.Fatal(err)
		}
	}

	// The exported SQL makes tables that pass.
	copied := openDB(t)
	schema := must[string](t)(approval.SchemaFor(approval.Tables{}))
	if schema != approval.Schema {
		t.Error("SchemaFor with default names differs from Schema")
	}
	exec(t, copied, schema)
	if err := approval.Verify(ctx, copied); err != nil {
		t.Error(err)
	}

	_, votes, found := strings.Cut(approval.Schema, "CREATE TABLE IF NOT EXISTS approval_decisions")
	if !found {
		t.Fatal("no decisions table in the schema")
	}
	votes = "CREATE TABLE IF NOT EXISTS approval_decisions" + votes
	for name, ddl := range map[string]string{
		"columns": "CREATE TABLE approval_decisions (id TEXT) STRICT",
		"strict":  strings.ReplaceAll(votes, " STRICT", ""),
	} {
		other := openDB(t)
		exec(t, other, ddl)
		if err := approval.Install(ctx, other); !errors.Is(err, approval.ErrSchemaMismatch) {
			t.Errorf("%s: install: %v", name, err)
		}
		// Nothing of a failed install stays.
		var n int
		if err := other.Read().QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE name = 'approvals'").Scan(&n); err != nil || n != 0 {
			t.Errorf("%s: %d tables left, %v", name, n, err)
		}
	}

	for name, tables := range map[string]approval.Tables{
		"quote": {Requests: `a"b`},
		"same":  {Requests: "x", Decisions: "X"},
	} {
		bad := approval.WithTables(tables)
		_, newErr := approval.NewSQLiteStore(db, bad)
		_, schemaErr := approval.SchemaFor(tables)
		for _, err := range []error{newErr, schemaErr, approval.Install(ctx, db, bad), approval.Verify(ctx, db, bad)} {
			if !errors.Is(err, approval.ErrInvalidOption) {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
	if err := approval.Install(ctx, nil); !errors.Is(err, approval.ErrInvalidOption) {
		t.Errorf("nil database: %v", err)
	}
}

// tableSink stores events in a table of the same database.
type tableSink struct {
	db   *sqlitedb.DB
	fail *bool
}

func (s tableSink) Write(ctx context.Context, e audit.Event) error {
	return s.WriteTx(ctx, s.db.Write(), e)
}

func (s tableSink) WriteTx(ctx context.Context, q audit.Querier, e audit.Event) error {
	if *s.fail {
		return errBoom
	}
	_, err := q.ExecContext(ctx, "INSERT INTO events (action, outcome) VALUES (?, ?)", e.Action, string(e.Outcome))
	return err
}

func count(t *testing.T, db *sqlitedb.DB, table string) int {
	t.Helper()
	var n int
	if err := db.Read().QueryRowContext(t.Context(), "SELECT count(*) FROM "+table).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestSQLiteTx(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openDB(t)
	exec(t, db, "CREATE TABLE events (action TEXT, outcome TEXT)")
	fail := false
	bus := pubsub.New[approval.Change]()
	sub := bus.Subscribe(32)
	defer sub.Close()
	m := newManager(t, newSQLite(t, db), approval.WithBus(bus),
		approval.WithRecorder(audit.New(tableSink{db: db, fail: &fail})))

	// A rolled back transaction leaves no request, event or hint.
	err := db.Tx(ctx, "rollback", func(tx *sqlitedb.Tx) error {
		r, err := m.RequestTx(ctx, tx, testOp(), testReq())
		if err != nil {
			return err
		}
		if _, err := m.DecideTx(ctx, tx, r.ID, yes("lena")); err != nil {
			return err
		}
		if _, err := m.ConsumeTx(ctx, tx, r.ID, testOp(), testReq()); err != nil {
			return err
		}
		if got, err := m.GetTx(ctx, tx, r.ID); err != nil || got.State != approval.Used {
			t.Errorf("read inside the transaction: %s, %v", got.State, err)
		}
		// A refusal inside the transaction is written in it.
		if _, err := m.ConsumeTx(ctx, tx, r.ID, testOp(), testReq()); !errors.Is(err, approval.ErrUsed) {
			t.Errorf("second use: %v", err)
		}
		return errBoom
	})
	if !errors.Is(err, errBoom) {
		t.Fatal(err)
	}
	if a, d, e := count(t, db, "approvals"), count(t, db, "approval_decisions"), count(t, db, "events"); a+d+e != 0 || len(sub.C()) != 0 {
		t.Fatalf("left %d requests, %d votes, %d events, %d hints", a, d, e, len(sub.C()))
	}

	var id string
	err = db.Tx(ctx, "commit", func(tx *sqlitedb.Tx) error {
		r, err := m.RequestTx(ctx, tx, testOp(), testReq())
		id = r.ID
		if len(sub.C()) != 0 {
			t.Error("hint before the commit")
		}
		return err
	})
	if err != nil || len(sub.C()) != 1 || count(t, db, "events") != 1 {
		t.Fatalf("after commit: %v, %d hints", err, len(sub.C()))
	}

	// A refusal in a committed transaction leaves its row.
	err = db.Tx(ctx, "refusal", func(tx *sqlitedb.Tx) error {
		if _, err := m.ConsumeTx(ctx, tx, id, testOp(), testReq()); !errors.Is(err, approval.ErrNotApproved) {
			t.Errorf("use of a pending request: %v", err)
		}
		return nil
	})
	if err != nil || count(t, db, "events WHERE outcome = 'denied'") != 1 {
		t.Fatalf("refusal not written: %v", err)
	}

	// An event that cannot be written takes the change with it.
	fail = true
	if _, err := m.Decide(ctx, id, yes("lena")); !errors.Is(err, errBoom) {
		t.Errorf("approve: %v", err)
	}
	if count(t, db, "approval_decisions") != 0 {
		t.Error("the vote stayed")
	}
	fail = false
	must[approval.Request](t)(m.Decide(ctx, id, yes("lena")))
	fail = true
	if _, err := m.Consume(ctx, id, testOp(), testReq()); !errors.Is(err, errBoom) {
		t.Errorf("consume: %v", err)
	}
	fail = false
	if got := must[approval.Request](t)(m.Get(ctx, id)); got.UsesLeft != 1 || got.State != approval.Approved {
		t.Errorf("after a lost consume: %s, %d uses", got.State, got.UsesLeft)
	}
	must[approval.Request](t)(m.Consume(ctx, id, testOp(), testReq()))
}

// A Tx method needs a transaction: autocommit would not be atomic.
func TestSQLiteTxNeedsTransaction(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openDB(t)
	store := newSQLite(t, db)
	m := newManager(t, store)
	for name, q := range map[string]approval.Querier{"nil": nil, "database": db.Write()} {
		_, err := m.RequestTx(ctx, q, testOp(), testReq())
		_, _, consumeErr := store.ConsumeTx(ctx, q, approval.Consumption{}, nil)
		for _, err := range []error{err, consumeErr, store.SaveTx(ctx, q, approval.Request{}, nil, nil)} {
			if !errors.Is(err, approval.ErrInvalidOption) {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
	if _, err := store.GetTx(ctx, nil, "x"); !errors.Is(err, approval.ErrInvalidOption) {
		t.Errorf("get: %v", err)
	}
	if _, err := approval.NewSQLiteStore(nil); !errors.Is(err, approval.ErrInvalidOption) {
		t.Errorf("new: %v", err)
	}
	tx := must[*sql.Tx](t)(db.Write().BeginTx(ctx, nil))
	must[approval.Request](t)(m.RequestTx(ctx, tx, testOp(), testReq()))
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// A connection without a transaction is misuse: each statement commits by
// itself, so a failing hook undoes nothing.
func TestSQLiteConnWithoutTransaction(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openDB(t)
	store := newSQLite(t, db)
	m := newManager(t, store)
	r := must[approval.Request](t)(m.Request(ctx, testOp(), testReq()))
	want := must[approval.Request](t)(m.Decide(ctx, r.ID, yes("lena")))
	conn := must[*sql.Conn](t)(db.Write().Conn(ctx))
	_, _, err := store.ConsumeTx(ctx, conn, approval.Consumption{
		ID: r.ID, Digest: want.Digest, At: time.Now(), Limit: 1,
	}, func(context.Context, approval.Querier, approval.Request) error { return errBoom })
	if closeErr := conn.Close(); closeErr != nil || !errors.Is(err, errBoom) {
		t.Fatal(err, closeErr)
	}
	if got := must[approval.Request](t)(m.Get(ctx, r.ID)); got.State != approval.Used {
		t.Errorf("state = %s", got.State)
	}
}

// A use of a row that cannot be decoded is recorded as refused.
func TestSQLiteCorruptUseIsRecorded(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	db := openDB(t)
	sink := &audit.MemorySink{}
	m := newManager(t, newSQLite(t, db), approval.WithRecorder(audit.New(sink)))
	r := must[approval.Request](t)(m.Request(ctx, testOp(), testReq()))
	exec(t, db, "UPDATE approvals SET requirement = 'x'")
	sink.Reset()
	if _, err := m.Consume(ctx, r.ID, testOp(), testReq()); !errors.Is(err, approval.ErrCorrupt) {
		t.Fatal(err)
	}
	if events := sink.Events(); len(events) != 1 || events[0].Outcome != audit.OutcomeDenied {
		t.Errorf("events = %q", summaries(events))
	}
}

func TestSQLiteCommitFailure(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	var fail string
	db := openDB(t, sqlitetest.CommitFault(func(name string) error {
		if name == fail {
			return errBoom
		}
		return nil
	}))
	bus := pubsub.New[approval.Change]()
	sub := bus.Subscribe(32)
	defer sub.Close()
	m := newManager(t, newSQLite(t, db), approval.WithBus(bus))

	fail = "approval.insert"
	if _, err := m.Request(ctx, testOp(), testReq()); !errors.Is(err, errBoom) {
		t.Errorf("request: %v", err)
	}
	fail = ""
	r := must[approval.Request](t)(m.Request(ctx, testOp(), testReq()))
	fail = "approval.save"
	if _, err := m.Decide(ctx, r.ID, yes("lena")); !errors.Is(err, errBoom) {
		t.Errorf("decide: %v", err)
	}
	fail = ""
	must[approval.Request](t)(m.Decide(ctx, r.ID, yes("lena")))
	fail = "approval.consume"
	if _, err := m.Consume(ctx, r.ID, testOp(), testReq()); !errors.Is(err, errBoom) {
		t.Errorf("consume: %v", err)
	}
	fail = ""
	must[approval.Request](t)(m.Consume(ctx, r.ID, testOp(), testReq()))
	var states []approval.State
	for len(sub.C()) > 0 {
		states = append(states, (<-sub.C()).State)
	}
	if want := []approval.State{approval.Pending, approval.Approved, approval.Used}; !slices.Equal(states, want) {
		t.Errorf("hints = %v", states)
	}
}

// A row that no longer matches its digest, or cannot be read, is not used.
func TestSQLiteCorrupt(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	for name, damage := range map[string]string{
		"operation":   `UPDATE approvals SET operation = replace(operation, '"replicas":3', '"replicas":9')`,
		"not JSON":    `UPDATE approvals SET operation = 'x'`,
		"requirement": `UPDATE approvals SET requirement = 'x'`,
		"new field":   `UPDATE approvals SET requirement = json_set(requirement, '$.only_weekdays', json('true'))`,
	} {
		db := openDB(t)
		m := newManager(t, newSQLite(t, db))
		r := must[approval.Request](t)(m.Request(ctx, testOp(), testReq()))
		must[approval.Request](t)(m.Decide(ctx, r.ID, yes("lena")))
		exec(t, db, damage)
		_, getErr := m.Get(ctx, r.ID)
		_, listErr := m.List(ctx, approval.Filter{})
		_, consumeErr := m.Consume(ctx, r.ID, testOp(), testReq())
		_, requestErr := m.Request(ctx, testOp(), testReq())
		for _, err := range []error{getErr, listErr, consumeErr, requestErr} {
			if !errors.Is(err, approval.ErrCorrupt) {
				t.Errorf("%s: %v", name, err)
			}
		}
	}
}

func TestSQLiteErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	for name, damage := range map[string]string{
		"no requests": "DROP TABLE approval_decisions; DROP TABLE approvals",
		"no votes":    "DROP TABLE approval_decisions",
		"bad vote": "DROP TABLE approval_decisions; CREATE TABLE approval_decisions (request_id, step, approvers, actor, approve, comment, at); " +
			"INSERT INTO approval_decisions SELECT id, 'x', '', '', 0, '', 0 FROM approvals",
		"no inserts": "CREATE TRIGGER t1 BEFORE INSERT ON approvals BEGIN SELECT RAISE(ABORT, 'no'); END; " +
			"CREATE TRIGGER t2 BEFORE UPDATE ON approvals BEGIN SELECT RAISE(ABORT, 'no'); END",
	} {
		db := openDB(t)
		store := newSQLite(t, db)
		m := newManager(t, store)
		r := must[approval.Request](t)(m.Request(ctx, testOp(), testReq()))
		must[approval.Request](t)(m.Decide(ctx, r.ID, yes("lena")))
		exec(t, db, damage)
		other := testOp()
		other.Resource = "service/db"
		_, requestErr := m.Request(ctx, other, testReq())
		_, consumeErr := m.Consume(ctx, r.ID, testOp(), testReq())
		failed := []error{consumeErr, requestErr}
		if name == "no votes" || name == "bad vote" {
			_, getErr := m.Get(ctx, r.ID)
			_, listErr := m.List(ctx, approval.Filter{})
			// A new request does not read votes.
			failed = []error{consumeErr, getErr, listErr}
		}
		for _, err := range failed {
			if err == nil {
				t.Errorf("%s: no error", name)
			}
		}
	}

	// A vote that cannot be written undoes the change of the request.
	db := openDB(t)
	m := newManager(t, newSQLite(t, db))
	r := must[approval.Request](t)(m.Request(ctx, testOp(), testReq()))
	exec(t, db, "CREATE TRIGGER t3 BEFORE INSERT ON approval_decisions BEGIN SELECT RAISE(ABORT, 'no'); END")
	if _, err := m.Decide(ctx, r.ID, yes("lena")); err == nil {
		t.Error("decide: no error")
	}
	if got := must[approval.Request](t)(m.Get(ctx, r.ID)); got.State != approval.Pending || got.Version != 1 {
		t.Errorf("state = %s, version %d", got.State, got.Version)
	}
}

func BenchmarkSQLiteRequestDecideConsume(b *testing.B) {
	ctx := b.Context()
	db := sqlitetest.Open(b, sqlitetest.TxMax(0))
	if err := approval.Install(ctx, db); err != nil {
		b.Fatal(err)
	}
	store, err := approval.NewSQLiteStore(db)
	if err != nil {
		b.Fatal(err)
	}
	m, err := approval.New(store, resolver)
	if err != nil {
		b.Fatal(err)
	}
	b.ReportAllocs()
	for b.Loop() {
		r, err := m.Request(ctx, testOp(), testReq())
		if err == nil {
			_, err = m.Decide(ctx, r.ID, yes("lena"))
		}
		if err == nil {
			_, err = m.Consume(ctx, r.ID, testOp(), testReq())
		}
		if err != nil {
			b.Fatal(err)
		}
	}
}
