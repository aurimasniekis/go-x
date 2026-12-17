package sqlidempotency_test

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	_ "modernc.org/sqlite" // the SQLite driver sqlitedb opens by default

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/humakit"
	"github.com/aurimasniekis/go-x/sqlidempotency"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

const key = "key-12345678"

type testClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

func newClock() *testClock { return &testClock{t: time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)} }

func openDB(t *testing.T, opts ...sqlidempotency.Option) *sqlitedb.DB {
	t.Helper()
	db := sqlitetest.Open(t)
	if err := sqlidempotency.Install(t.Context(), db, opts...); err != nil {
		t.Fatalf("Install: %v", err)
	}
	return db
}

func newStore(t *testing.T, db *sqlitedb.DB, opts ...sqlidempotency.Option) *sqlidempotency.Store {
	t.Helper()
	s, err := sqlidempotency.New(db, opts...)
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	return s
}

func newIdem(t *testing.T, opts ...sqlidempotency.Option) *humakit.Idempotency {
	t.Helper()
	return &humakit.Idempotency{Store: newStore(t, openDB(t), opts...)}
}

func TestReplay(t *testing.T) {
	t.Parallel()
	ix := newIdem(t)
	runs := 0
	fn := func() (map[string]int, error) { runs++; return map[string]int{"n": runs}, nil }
	ctx := t.Context()

	first, replayed, err := humakit.Idempotent(ctx, ix, "u1:create", key, map[string]string{"n": "a"}, fn)
	if err != nil || replayed || first["n"] != 1 {
		t.Fatalf("first = %v, %v, %v", first, replayed, err)
	}
	again, replayed, err := humakit.Idempotent(ctx, ix, "u1:create", key, map[string]string{"n": "a"}, fn)
	if err != nil || !replayed || again["n"] != 1 || runs != 1 {
		t.Fatalf("replay = %v, %v, %v (runs %d)", again, replayed, err, runs)
	}
	other, replayed, err := humakit.Idempotent(ctx, ix, "u2:create", key, map[string]string{"n": "a"}, fn)
	if err != nil || replayed || other["n"] != 2 {
		t.Fatalf("other scope = %v, %v, %v", other, replayed, err)
	}
}

func TestConflictOnDifferentBody(t *testing.T) {
	t.Parallel()
	ix := newIdem(t)
	fn := func() (int, error) { return 1, nil }
	if _, _, err := humakit.Idempotent(t.Context(), ix, "s", key, map[string]string{"n": "a"}, fn); err != nil {
		t.Fatal(err)
	}
	_, _, err := humakit.Idempotent(t.Context(), ix, "s", key, map[string]string{"n": "b"}, fn)
	if !errors.Is(err, apperr.ErrConflict) {
		t.Fatalf("err = %v, want conflict", err)
	}
}

func TestErrorsAreNotStored(t *testing.T) {
	t.Parallel()
	ix := newIdem(t)
	boom := errors.New("boom")
	if _, _, err := humakit.Idempotent(t.Context(), ix, "s", key, nil, func() (int, error) { return 0, boom }); !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	v, replayed, err := humakit.Idempotent(t.Context(), ix, "s", key, nil, func() (int, error) { return 7, nil })
	if err != nil || replayed || v != 7 {
		t.Fatalf("retry = %d, %v, %v", v, replayed, err)
	}
}

func TestExpiry(t *testing.T) {
	t.Parallel()
	clk := newClock()
	ix := newIdem(t, sqlidempotency.WithClock(clk.Now), sqlidempotency.WithTTL(time.Hour))
	runs := 0
	run := func() (int, bool) {
		v, replayed, err := humakit.Idempotent(t.Context(), ix, "s", key, nil, func() (int, error) { runs++; return runs, nil })
		if err != nil {
			t.Fatal(err)
		}
		return v, replayed
	}
	if v, replayed := run(); v != 1 || replayed {
		t.Fatalf("first = %d, %v", v, replayed)
	}
	clk.Advance(time.Hour - time.Millisecond)
	if v, replayed := run(); v != 1 || !replayed {
		t.Fatalf("before expiry = %d, %v", v, replayed)
	}
	clk.Advance(time.Millisecond)
	if v, replayed := run(); v != 2 || replayed {
		t.Fatalf("after expiry = %d, %v", v, replayed)
	}
	if v, replayed := run(); v != 2 || !replayed {
		t.Fatalf("after re-run = %d, %v", v, replayed)
	}
}

func TestConcurrentSameKeyRunsOnce(t *testing.T) {
	t.Parallel()
	ix := newIdem(t)
	var runs atomic.Int32
	var wg sync.WaitGroup
	results := make([]int, 8)
	for i := range results {
		wg.Go(func() {
			v, _, err := humakit.Idempotent(context.Background(), ix, "s", key, "same", func() (int, error) {
				time.Sleep(10 * time.Millisecond)
				return int(runs.Add(1)), nil
			})
			if err != nil {
				t.Error(err)
			}
			results[i] = v
		})
	}
	wg.Wait()
	if runs.Load() != 1 {
		t.Fatalf("fn ran %d times", runs.Load())
	}
	for _, v := range results {
		if v != 1 {
			t.Fatalf("results = %v", results)
		}
	}
}

func TestSurvivesReopen(t *testing.T) {
	t.Parallel()
	path := t.TempDir() + "/idem.db"
	ctx := t.Context()
	open := func() *humakit.Idempotency {
		db, err := sqlitedb.Open(ctx, path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = db.Close() })
		if err := sqlidempotency.Install(ctx, db); err != nil {
			t.Fatal(err)
		}
		return &humakit.Idempotency{Store: newStore(t, db)}
	}
	runs := 0
	fn := func() (int, error) { runs++; return runs, nil }

	db1, err := sqlitedb.Open(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if err := sqlidempotency.Install(ctx, db1); err != nil {
		t.Fatal(err)
	}
	if _, _, err := humakit.Idempotent(ctx, &humakit.Idempotency{Store: newStore(t, db1)}, "s", key, "req", fn); err != nil {
		t.Fatal(err)
	}
	if err := db1.Close(); err != nil {
		t.Fatal(err)
	}

	v, replayed, err := humakit.Idempotent(ctx, open(), "s", key, "req", fn)
	if err != nil || !replayed || v != 1 || runs != 1 {
		t.Fatalf("after reopen = %d, %v, %v (runs %d)", v, replayed, err, runs)
	}
}

func TestSharedAcrossStores(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	a, b := &humakit.Idempotency{Store: newStore(t, db)}, &humakit.Idempotency{Store: newStore(t, db)}
	fn := func() (int, error) { return 5, nil }
	if _, _, err := humakit.Idempotent(t.Context(), a, "s", key, nil, fn); err != nil {
		t.Fatal(err)
	}
	if _, replayed, err := humakit.Idempotent(t.Context(), b, "s", key, nil, func() (int, error) { return 6, nil }); err != nil || !replayed {
		t.Fatalf("second store: replayed %v, err %v", replayed, err)
	}
}

func TestPutReplacesAndEmptyRecord(t *testing.T) {
	t.Parallel()
	s := newStore(t, openDB(t))
	ctx := t.Context()
	if err := s.Put(ctx, "k", humakit.IdempotencyRecord{RequestHash: []byte{1}, Body: []byte("a")}); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, "k", humakit.IdempotencyRecord{}); err != nil {
		t.Fatal(err)
	}
	rec, ok, err := s.Get(ctx, "k")
	if err != nil || !ok || len(rec.RequestHash) != 0 || len(rec.Body) != 0 {
		t.Fatalf("Get = %+v, %v, %v", rec, ok, err)
	}
	if _, ok, err := s.Get(ctx, "missing"); err != nil || ok {
		t.Fatalf("missing = %v, %v", ok, err)
	}
}

func TestPurge(t *testing.T) {
	t.Parallel()
	clk := newClock()
	db := openDB(t)
	s := newStore(t, db, sqlidempotency.WithClock(clk.Now), sqlidempotency.WithTTL(time.Hour))
	ctx := t.Context()
	const n = 2500 // more than one purge batch
	// One statement seeds the expired rows quickly (a CTE counts to n).
	if _, err := db.Write().ExecContext(ctx, `WITH RECURSIVE c(i) AS (SELECT 1 UNION ALL SELECT i + 1 FROM c WHERE i < ?)
		INSERT INTO http_idempotency SELECT 'old' || i, x'', x'', 0, 1 FROM c`, n); err != nil {
		t.Fatal(err)
	}
	if err := s.Put(ctx, "fresh", humakit.IdempotencyRecord{Body: []byte("x")}); err != nil {
		t.Fatal(err)
	}
	got, err := s.Purge(ctx)
	if err != nil || got != n {
		t.Fatalf("Purge = %d, %v; want %d", got, err, n)
	}
	if _, ok, _ := s.Get(ctx, "fresh"); !ok {
		t.Fatal("fresh record was purged")
	}
	clk.Advance(2 * time.Hour)
	if got, err := s.Purge(ctx); err != nil || got != 1 {
		t.Fatalf("second Purge = %d, %v", got, err)
	}
}

func TestPurgeCanceled(t *testing.T) {
	t.Parallel()
	s := newStore(t, openDB(t))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Purge(ctx); err == nil {
		t.Fatal("Purge with a canceled context succeeded")
	}
	if err := s.Put(ctx, "k", humakit.IdempotencyRecord{}); err == nil {
		t.Fatal("Put with a canceled context succeeded")
	}
	if _, _, err := s.Get(ctx, "k"); err == nil {
		t.Fatal("Get with a canceled context succeeded")
	}
}

func TestCustomTable(t *testing.T) {
	t.Parallel()
	opt := sqlidempotency.WithTable("svc_idem")
	db := sqlitetest.Open(t)
	if err := sqlidempotency.Install(t.Context(), db, opt); err != nil {
		t.Fatal(err)
	}
	if err := sqlidempotency.Verify(t.Context(), db, opt); err != nil {
		t.Fatalf("Verify custom: %v", err)
	}
	if err := sqlidempotency.Verify(t.Context(), db); !errors.Is(err, sqlitedb.ErrTableMissing) {
		t.Fatalf("Verify default = %v, want ErrTableMissing", err)
	}
	ix := &humakit.Idempotency{Store: newStore(t, db, opt)}
	if _, _, err := humakit.Idempotent(t.Context(), ix, "s", key, nil, func() (int, error) { return 1, nil }); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.Read().QueryRowContext(t.Context(), "SELECT count(*) FROM svc_idem").Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows = %d, %v", n, err)
	}
}

func TestInstallIsIdempotentAndRejectsOtherColumns(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	ctx := t.Context()
	if err := sqlidempotency.Install(ctx, db); err != nil {
		t.Fatalf("second Install: %v", err)
	}
	if err := sqlidempotency.Verify(ctx, db); err != nil {
		t.Fatalf("Verify: %v", err)
	}
	if _, err := db.Write().ExecContext(ctx, "CREATE TABLE other_idem (key TEXT PRIMARY KEY, at_us INTEGER)"); err != nil {
		t.Fatal(err)
	}
	opt := sqlidempotency.WithTable("other_idem")
	if err := sqlidempotency.Install(ctx, db, opt); !errors.Is(err, sqlitedb.ErrSchemaMismatch) {
		t.Fatalf("Install over another table = %v, want ErrSchemaMismatch", err)
	}
	if err := sqlidempotency.Verify(ctx, db, opt); !errors.Is(err, sqlitedb.ErrSchemaMismatch) {
		t.Fatalf("Verify over another table = %v, want ErrSchemaMismatch", err)
	}
}

func TestSchemaFor(t *testing.T) {
	t.Parallel()
	got, err := sqlidempotency.SchemaFor()
	if err != nil || got != sqlidempotency.Schema {
		t.Fatalf("SchemaFor() = %v", err)
	}
	got, err = sqlidempotency.SchemaFor(sqlidempotency.WithTable("a_b"))
	if err != nil || got == sqlidempotency.Schema {
		t.Fatalf("SchemaFor(a_b) = %q, %v", got, err)
	}
	db := sqlitetest.Open(t)
	if _, err := db.Write().ExecContext(t.Context(), got); err != nil {
		t.Fatalf("custom schema does not run: %v", err)
	}
	if err := sqlidempotency.Verify(t.Context(), db, sqlidempotency.WithTable("a_b")); err != nil {
		t.Fatal(err)
	}
}

func TestInvalidOptions(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t)
	bad := map[string]sqlidempotency.Option{
		"empty table":  sqlidempotency.WithTable(""),
		"quoted table": sqlidempotency.WithTable("a; drop table x"),
		"digit table":  sqlidempotency.WithTable("1a"),
		"long table":   sqlidempotency.WithTable(string(make([]byte, 65))),
		"zero ttl":     sqlidempotency.WithTTL(0),
		"negative ttl": sqlidempotency.WithTTL(-time.Second),
		"nil clock":    sqlidempotency.WithClock(nil),
	}
	for name, opt := range bad {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if _, err := sqlidempotency.New(db, opt); !errors.Is(err, sqlidempotency.ErrInvalidOption) {
				t.Errorf("New = %v", err)
			}
			if err := sqlidempotency.Install(t.Context(), db, opt); !errors.Is(err, sqlidempotency.ErrInvalidOption) {
				t.Errorf("Install = %v", err)
			}
			if err := sqlidempotency.Verify(t.Context(), db, opt); !errors.Is(err, sqlidempotency.ErrInvalidOption) {
				t.Errorf("Verify = %v", err)
			}
			if _, err := sqlidempotency.SchemaFor(opt); !errors.Is(err, sqlidempotency.ErrInvalidOption) {
				t.Errorf("SchemaFor = %v", err)
			}
		})
	}
	if _, err := sqlidempotency.New(nil); !errors.Is(err, sqlidempotency.ErrInvalidOption) {
		t.Errorf("New(nil) = %v", err)
	}
	if err := sqlidempotency.Install(t.Context(), nil); !errors.Is(err, sqlidempotency.ErrInvalidOption) {
		t.Errorf("Install(nil) = %v", err)
	}
	if err := sqlidempotency.Verify(t.Context(), nil); !errors.Is(err, sqlidempotency.ErrInvalidOption) {
		t.Errorf("Verify(nil) = %v", err)
	}
}

func TestMissingTableErrors(t *testing.T) {
	t.Parallel()
	s := newStore(t, sqlitetest.Open(t)) // no Install
	if _, _, err := s.Get(t.Context(), "k"); err == nil {
		t.Error("Get without table succeeded")
	}
	if err := s.Put(t.Context(), "k", humakit.IdempotencyRecord{}); err == nil {
		t.Error("Put without table succeeded")
	}
	if _, err := s.Purge(t.Context()); err == nil {
		t.Error("Purge without table succeeded")
	}
}
