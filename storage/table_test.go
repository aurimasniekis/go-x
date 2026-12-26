package storage_test

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
	"github.com/aurimasniekis/go-x/storage"
)

func TestTable(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t)
	exec(t, db, "CREATE TABLE jobs (id INTEGER PRIMARY KEY, state TEXT, payload TEXT, result BLOB, finished_at INTEGER)")
	insert := func(state string, payload, result, at any) {
		t.Helper()
		exec(t, db, "INSERT INTO jobs (state, payload, result, finished_at) VALUES (?, ?, ?, ?)", state, payload, result, at)
	}
	insert("done", "abc", []byte{1, 2}, ago(10*day)) // old: 5 bytes
	insert("failed", "é", nil, ago(9*day))           // old: 2 bytes
	insert("running", "live", nil, ago(20*day))      // old but kept by Where
	insert("done", "new", nil, ago(day))             // too new
	insert("done", "zero", nil, 0)                   // no time
	insert("done", "neg", nil, -5)                   // no time
	insert("done", "null", nil, nil)                 // no time
	src := storage.Table{
		Name: "jobs", TimeColumn: "finished_at", SizeColumns: []string{"payload", "result"},
		Where: "state IN ('done', 'failed') -- finished only",
	}
	s := newStorage(t, db, "", src)

	list, err := s.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := storage.Usage{Count: 7, Bytes: 3 + 2 + 2 + 4 + 3 + 4 + 3 + 4, Oldest: now.Add(-20 * day)}
	if got := list[0].Usage; got != want {
		t.Errorf("usage = %+v, want %+v", got, want)
	}

	preview, err := s.Cleanup(t.Context(), "c", 7*day, true)
	if err != nil {
		t.Fatal(err)
	}
	wantResult := storage.Result{Count: 2, Bytes: 7, Before: now.Add(-7 * day), DryRun: true}
	if preview != wantResult {
		t.Errorf("preview = %+v, want %+v", preview, wantResult)
	}
	if n := count(t, db, "jobs"); n != 7 {
		t.Fatalf("a dry run removed rows: %d left", n)
	}
	got, err := s.CleanupBefore(t.Context(), "c", preview.Before, false)
	if err != nil {
		t.Fatal(err)
	}
	wantResult.DryRun = false
	if got != wantResult {
		t.Errorf("cleanup = %+v, want %+v", got, wantResult)
	}
	if n := count(t, db, "jobs"); n != 5 {
		t.Errorf("%d rows left, want 5", n)
	}
}

func TestTableEmpty(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t)
	exec(t, db, "CREATE TABLE logs (at INTEGER)")
	s := newStorage(t, db, "", storage.Table{Name: "logs", TimeColumn: "at"})
	list, err := s.List(t.Context())
	if err != nil || list[0].Usage != (storage.Usage{}) {
		t.Fatalf("List = %+v, %v", list, err)
	}
	for _, dryRun := range []bool{true, false} {
		res, err := s.Cleanup(t.Context(), "c", day, dryRun)
		if err != nil || res.Count != 0 || res.Bytes != 0 {
			t.Errorf("Cleanup(dryRun=%v) = %+v, %v", dryRun, res, err)
		}
	}
}

// Deletes run in batches; a confirmation that comes later removes exactly
// what the preview showed, for both kinds of table.
func TestTableBatches(t *testing.T) {
	t.Parallel()
	schemas := map[string]string{
		"rowid":         "CREATE TABLE events (tenant TEXT, n INTEGER, at INTEGER NOT NULL, body TEXT)",
		"without rowid": "CREATE TABLE events (tenant TEXT, n INTEGER, at INTEGER NOT NULL, body TEXT, PRIMARY KEY (tenant, n)) WITHOUT ROWID",
	}
	for name, schema := range schemas {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			db := sqlitetest.Open(t, sqlitetest.TxMax(0))
			exec(t, db, schema)
			// 2500 rows older than a week, with equal times.
			exec(t, db, `WITH RECURSIVE c(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM c WHERE n < 2500)
				INSERT INTO events SELECT 'a', n, ?, 'xx' FROM c`, ago(10*day))
			clock := now
			s := newStorage(t, db, "", storage.Table{Name: "EVENTS", TimeColumn: "at", SizeColumns: []string{"body"}},
				storage.WithClock(func() time.Time { return clock }))
			preview, err := s.Cleanup(t.Context(), "c", 7*day, true)
			if err != nil {
				t.Fatal(err)
			}
			// A row that becomes old enough only after the preview stays.
			exec(t, db, "INSERT INTO events VALUES ('b', 1, ?, 'xx')", ago(6*day))
			clock = now.Add(30 * day)
			got, err := s.CleanupBefore(t.Context(), "c", preview.Before, false)
			if err != nil {
				t.Fatal(err)
			}
			if got.Count != 2500 || got.Bytes != 5000 || preview.Count != got.Count || preview.Bytes != got.Bytes {
				t.Errorf("preview %+v, cleanup %+v", preview, got)
			}
			if n := count(t, db, "events"); n != 1 {
				t.Errorf("%d rows left, want 1", n)
			}
		})
	}
}

func TestTableTriggerKeepsRows(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t)
	exec(t, db, "CREATE TABLE logs (at INTEGER)")
	exec(t, db, "CREATE TRIGGER keep BEFORE DELETE ON logs BEGIN SELECT RAISE(IGNORE); END")
	exec(t, db, "INSERT INTO logs VALUES (?)", ago(2*day))
	s := newStorage(t, db, "", storage.Table{Name: "logs", TimeColumn: "at"})
	res, err := s.Cleanup(t.Context(), "c", day, false)
	if err != nil || res.Count != 0 {
		t.Fatalf("Cleanup = %+v, %v", res, err)
	}
}

// A failure in the second batch reports the first; a busy retry does not
// count a batch twice.
func TestTableFailure(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	tests := []struct {
		name    string
		fault   error
		wantErr error
		want    int64
	}{
		{name: "failure", fault: boom, wantErr: boom, want: 1000},
		{name: "busy retry", fault: sqlitetest.Busy(), want: 1500},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var commits atomic.Int32
			db := sqlitetest.Open(t, sqlitetest.TxMax(0), sqlitetest.CommitFault(func(name string) error {
				if name == "storage.cleanup" && commits.Add(1) == 2 {
					return tt.fault
				}
				return nil
			}))
			exec(t, db, "CREATE TABLE logs (at INTEGER, body TEXT)")
			exec(t, db, `WITH RECURSIVE c(n) AS (SELECT 1 UNION ALL SELECT n + 1 FROM c WHERE n < 1500)
				INSERT INTO logs SELECT ?, 'x' FROM c`, ago(2*day))
			s := newStorage(t, db, "", storage.Table{Name: "logs", TimeColumn: "at", SizeColumns: []string{"body"}})
			res, err := s.Cleanup(t.Context(), "c", day, false)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("error = %v, want %v", err, tt.wantErr)
			}
			if res.Count != tt.want || res.Bytes != tt.want {
				t.Errorf("result = %+v, want %d", res, tt.want)
			}
			if n := count(t, db, "logs"); n != 1500-tt.want {
				t.Errorf("%d rows left", n)
			}
		})
	}
}

func TestTableErrors(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t)
	exec(t, db, "CREATE TABLE logs (at INTEGER)")
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	tests := []struct {
		name  string
		table storage.Table
	}{
		{name: "missing table", table: storage.Table{Name: "nope", TimeColumn: "at"}},
		// A misspelled column must not be read as a string.
		{name: "missing time column", table: storage.Table{Name: "logs", TimeColumn: "att"}},
		{name: "missing size column", table: storage.Table{Name: "logs", TimeColumn: "at", SizeColumns: []string{"body"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newStorage(t, db, "", tt.table)
			if _, err := s.List(t.Context()); err == nil {
				t.Error("List succeeded")
			}
			for _, dryRun := range []bool{true, false} {
				if _, err := s.Cleanup(t.Context(), "c", day, dryRun); err == nil {
					t.Errorf("Cleanup(dryRun=%v) succeeded", dryRun)
				}
			}
		})
	}
	s := newStorage(t, db, "", storage.Table{Name: "logs", TimeColumn: "at"})
	if _, err := s.Cleanup(canceled, "c", day, false); !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v", err)
	}
}
