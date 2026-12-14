package sqlitedb_test

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// putKV writes one row in a write transaction.
func putKV(tb testing.TB, db *sqlitedb.DB, k string, v int) {
	tb.Helper()
	err := db.Tx(tb.Context(), "put", func(tx *sqlitedb.Tx) error {
		_, err := tx.ExecContext(tb.Context(), "INSERT INTO kv (k, v) VALUES (?, ?)", k, v)
		return err
	})
	if err != nil {
		tb.Fatal(err)
	}
}

func TestCheckpoint(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		mode    sqlitedb.CheckpointMode
		wantErr error
	}{
		{"passive", sqlitedb.CheckpointPassive, nil},
		{"full", sqlitedb.CheckpointFull, nil},
		{"restart", sqlitedb.CheckpointRestart, nil},
		{"truncate", sqlitedb.CheckpointTruncate, nil},
		{"invalid", "BOGUS", sqlitedb.ErrInvalidOption},
		{"empty", "", sqlitedb.ErrInvalidOption},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db := openDB(t)
			putKV(t, db, "a", 1)
			res, err := db.Checkpoint(t.Context(), tt.mode)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("Checkpoint = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr == nil && (res.Busy || res.Checkpointed != res.LogFrames) {
				t.Errorf("result = %+v, want a complete checkpoint", res)
			}
		})
	}
}

func TestCheckpointTruncateEmptiesWAL(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	putKV(t, db, "a", 1)
	_, walBefore := db.Sizes()
	if walBefore == 0 {
		t.Fatal("WAL is empty after a write")
	}
	if _, err := db.Checkpoint(t.Context(), sqlitedb.CheckpointTruncate); err != nil {
		t.Fatal(err)
	}
	dbBytes, walBytes := db.Sizes()
	if walBytes != 0 || dbBytes == 0 {
		t.Errorf("Sizes = %d, %d, want a database and an empty WAL", dbBytes, walBytes)
	}
}

func TestSizesMissingFiles(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	_ = db.Close()
	if err := os.Remove(db.Path()); err != nil {
		t.Fatal(err)
	}
	if d, w := db.Sizes(); d != 0 || w != 0 {
		t.Errorf("Sizes = %d, %d, want 0, 0", d, w)
	}
}

func TestIncrementalVacuum(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	ctx := t.Context()
	if _, err := db.Write().ExecContext(ctx, "CREATE TABLE blobs (b BLOB)"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(ctx, "INSERT INTO blobs VALUES (zeroblob(400000))"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Write().ExecContext(ctx, "DELETE FROM blobs"); err != nil {
		t.Fatal(err)
	}
	free := func() int {
		var n int
		if err := db.Write().QueryRowContext(ctx, "PRAGMA freelist_count").Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := free()
	if before < 10 {
		t.Fatalf("freelist = %d, want pages to free", before)
	}
	if err := db.IncrementalVacuum(ctx, 5); err != nil {
		t.Fatal(err)
	}
	if got := free(); got != before-5 {
		t.Errorf("freelist after 5 pages = %d, want %d", got, before-5)
	}
	if err := db.IncrementalVacuum(ctx, 0); err != nil {
		t.Fatal(err)
	}
	if got := free(); got != 0 {
		t.Errorf("freelist after full vacuum = %d, want 0", got)
	}
}

func TestMaintenanceErrorsFeedHealth(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	_ = db.Close()
	ctx := t.Context()
	if _, err := db.Checkpoint(ctx, sqlitedb.CheckpointPassive); err == nil {
		t.Error("Checkpoint on a closed DB succeeded")
	}
	if err := db.IncrementalVacuum(ctx, 1); err == nil {
		t.Error("IncrementalVacuum on a closed DB succeeded")
	}
	if err := db.QuickCheck(ctx); err == nil {
		t.Error("QuickCheck on a closed DB succeeded")
	}
	if err := db.IntegrityCheck(ctx); err == nil {
		t.Error("IntegrityCheck on a closed DB succeeded")
	}
}

func TestChecksOnHealthyDB(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	putKV(t, db, "a", 1)
	if err := db.QuickCheck(t.Context()); err != nil {
		t.Errorf("QuickCheck = %v", err)
	}
	if err := db.IntegrityCheck(t.Context()); err != nil {
		t.Errorf("IntegrityCheck = %v", err)
	}
	if got := db.Health().Status().State; got != sqlitedb.HealthOK {
		t.Errorf("health = %q", got)
	}
}

// corruptDB returns a database whose data pages are overwritten with noise.
func corruptDB(t *testing.T) *sqlitedb.DB {
	t.Helper()
	path := filepath.Join(t.TempDir(), "bad.db")
	db, err := sqlitedb.Open(t.Context(), path, sqlitedb.WithBusyTimeout(0))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	createKV(t, db)
	for i := range 200 {
		if _, err := db.Write().ExecContext(t.Context(), "INSERT INTO kv (k, v) VALUES (?, ?)", "key"+strings.Repeat("x", 50)+string(rune('a'+i%26))+string(rune('A'+i/26)), i); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := db.Checkpoint(t.Context(), sqlitedb.CheckpointTruncate); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	noise := make([]byte, fi.Size()-4096)
	for i := range noise {
		noise[i] = byte(i*7 + 3)
	}
	if _, err := f.WriteAt(noise, 4096); err != nil {
		t.Fatal(err)
	}
	return db
}

func TestChecksReportCorruption(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		check func(*sqlitedb.DB) error
	}{
		{"quick check", func(db *sqlitedb.DB) error { return db.QuickCheck(t.Context()) }},
		{"integrity check", func(db *sqlitedb.DB) error { return db.IntegrityCheck(t.Context()) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db := corruptDB(t)
			err := tt.check(db)
			if !sqlitedb.IsCorrupt(err) {
				t.Fatalf("check = %v, want a corruption error", err)
			}
			if got := db.Health().Status().State; got != sqlitedb.HealthFailed {
				t.Errorf("health = %q, want failed", got)
			}
		})
	}
}

func TestVerifyPragmas(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		opts    []sqlitedb.Option
		wantErr bool
	}{
		{"defaults", nil, false},
		{"full synchronous", []sqlitedb.Option{sqlitedb.WithSynchronous(sqlitedb.SynchronousFull)}, false},
		{"extra synchronous", []sqlitedb.Option{sqlitedb.WithSynchronous(sqlitedb.SynchronousExtra)}, false},
		{"off synchronous", []sqlitedb.Option{sqlitedb.WithSynchronous(sqlitedb.SynchronousOff)}, false},
		{"one reader", []sqlitedb.Option{sqlitedb.WithReaders(1)}, false},
		{"custom busy timeout", []sqlitedb.Option{sqlitedb.WithBusyTimeout(1234 * time.Millisecond)}, false},
		{"foreign keys off", []sqlitedb.Option{sqlitedb.WithPragma("PRAGMA foreign_keys = OFF")}, true},
		{"reader writable", []sqlitedb.Option{sqlitedb.WithPragma("PRAGMA query_only = OFF")}, true},
		{"trusted schema", []sqlitedb.Option{sqlitedb.WithPragma("PRAGMA trusted_schema = ON")}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			db := openDB(t, tt.opts...)
			err := db.VerifyPragmas(t.Context())
			if tt.wantErr != errors.Is(err, sqlitedb.ErrPragma) {
				t.Fatalf("VerifyPragmas = %v, want ErrPragma: %v", err, tt.wantErr)
			}
			if !tt.wantErr && err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestVerifyPragmasContextDone(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := db.VerifyPragmas(ctx); err == nil {
		t.Error("VerifyPragmas with a canceled context succeeded")
	}
}

func TestWriterQueue(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	ctx := t.Context()
	if got := db.WriterQueue(); got != 0 {
		t.Fatalf("idle WriterQueue = %d", got)
	}
	holding, release := make(chan struct{}), make(chan struct{})
	first := make(chan error, 1)
	go func() {
		first <- db.Tx(ctx, "hold", func(*sqlitedb.Tx) error {
			close(holding)
			<-release
			return nil
		})
	}()
	<-holding
	second := make(chan error, 1)
	go func() { second <- db.Tx(ctx, "wait", func(*sqlitedb.Tx) error { return nil }) }()
	for db.WriterQueue() != 1 {
		runtime.Gosched()
	}
	close(release)
	for _, c := range []chan error{first, second} {
		if err := <-c; err != nil {
			t.Fatal(err)
		}
	}
	if got := db.WriterQueue(); got != 0 {
		t.Errorf("WriterQueue after both finished = %d", got)
	}
}

// Close waits for connections that are still in use after the transactions
// ended, and keeps the lock when they are not released in time.
func TestCloseDrainsConnections(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	sqlitedb.SetCloseWait(db, 10*time.Second)
	rows, err := db.Read().QueryContext(t.Context(), "SELECT k FROM kv")
	if err != nil {
		t.Fatal(err)
	}
	closed := make(chan error, 1)
	go func() { closed <- db.Close() }()
	// Wait until Close closed the pool: the connection of rows is still open.
	for db.Read().PingContext(t.Context()) == nil {
		runtime.Gosched()
	}
	select {
	case err := <-closed:
		t.Fatalf("Close returned %v while a reader connection was in use", err)
	default:
	}
	_ = rows.Close()
	if err := <-closed; err != nil {
		t.Fatalf("Close = %v", err)
	}
}

func TestCloseTimeoutWithLeakedRows(t *testing.T) {
	t.Parallel()
	db := openDB(t)
	sqlitedb.SetCloseWait(db, 20*time.Millisecond)
	var rows *sql.Rows
	rows, err := db.Read().QueryContext(t.Context(), "SELECT k FROM kv")
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); !errors.Is(err, sqlitedb.ErrCloseTimeout) {
		t.Fatalf("Close = %v, want ErrCloseTimeout", err)
	}
	_ = rows.Close()
}
