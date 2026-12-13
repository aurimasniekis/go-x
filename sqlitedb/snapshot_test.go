package sqlitedb_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

func TestSnapshotAfterClose(t *testing.T) {
	t.Parallel()
	db, err := sqlitedb.Open(t.Context(), filepath.Join(t.TempDir(), "c.db"))
	if err != nil {
		t.Fatal(err)
	}
	_ = db.Close()
	dst := filepath.Join(t.TempDir(), "copy.db")
	if err := db.Snapshot(t.Context(), dst); !errors.Is(err, sqlitedb.ErrClosed) {
		t.Errorf("Snapshot after Close = %v, want ErrClosed", err)
	}
	if _, err := os.Stat(dst); err == nil {
		t.Error("snapshot file was created")
	}
}

func TestSnapshot(t *testing.T) {
	t.Parallel()
	db := openDB(t, sqlitedb.WithFileMode(0o640))
	ctx := t.Context()
	if err := db.Tx(ctx, "seed", func(tx *sqlitedb.Tx) error {
		for i, k := range []string{"a", "b", "c"} {
			if err := put(ctx, tx, k, i); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	dst := filepath.Join(t.TempDir(), "backups", "copy.db")
	if err := db.Snapshot(ctx, dst); err != nil {
		t.Fatalf("Snapshot: %v", err)
	}
	if runtime.GOOS != "windows" {
		fi, err := os.Stat(dst)
		if err != nil {
			t.Fatal(err)
		}
		if got := fi.Mode().Perm(); got != 0o640 {
			t.Errorf("snapshot mode = %o, want 640", got)
		}
	}
	snap, err := sqlitedb.Open(ctx, dst)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = snap.Close() })
	if got := count(t.Context(), t, snap.Read()); got != 3 {
		t.Errorf("snapshot rows = %d, want 3", got)
	}

	t.Run("exists", func(t *testing.T) {
		t.Parallel()
		if err := db.Snapshot(ctx, dst); !errors.Is(err, fs.ErrExist) {
			t.Fatalf("Snapshot over an existing file = %v, want fs.ErrExist", err)
		}
	})
	t.Run("invalid path", func(t *testing.T) {
		t.Parallel()
		if err := db.Snapshot(ctx, ":memory:"); !errors.Is(err, sqlitedb.ErrInvalidPath) {
			t.Fatalf("Snapshot(:memory:) = %v, want ErrInvalidPath", err)
		}
	})
	t.Run("canceled", func(t *testing.T) {
		t.Parallel()
		cctx, cancel := context.WithCancel(ctx)
		cancel()
		p := filepath.Join(t.TempDir(), "never.db")
		if err := db.Snapshot(cctx, p); !errors.Is(err, context.Canceled) {
			t.Fatalf("Snapshot with canceled ctx = %v, want context.Canceled", err)
		}
		if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("partial snapshot left behind: %v", err)
		}
	})
	t.Run("parent is a file", func(t *testing.T) {
		t.Parallel()
		p := filepath.Join(t.TempDir(), "file")
		if err := os.WriteFile(p, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := db.Snapshot(ctx, filepath.Join(p, "x.db")); err == nil {
			t.Fatal("Snapshot under a file succeeded")
		}
	})
}
