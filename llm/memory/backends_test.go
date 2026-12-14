package memory_test

import (
	"database/sql"
	"testing"

	_ "modernc.org/sqlite"

	"github.com/aurimasniekis/go-x/llm/memory"
	"github.com/aurimasniekis/go-x/llm/memory/memorytest"
	"github.com/aurimasniekis/go-x/objstore"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

func TestConformanceMemory(t *testing.T) {
	t.Parallel()
	memorytest.Run(t, func(t *testing.T) memorytest.Backend {
		t.Helper()
		m := memory.NewMemory()
		return memorytest.Backend{Blobs: m, Heads: m}
	})
}

func newDir(tb testing.TB) *memory.Dir {
	tb.Helper()
	d, err := memory.NewDir(tb.TempDir() + "/store")
	if err != nil {
		tb.Fatal(err)
	}
	return d
}

func TestConformanceDir(t *testing.T) {
	t.Parallel()
	memorytest.Run(t, func(t *testing.T) memorytest.Backend {
		t.Helper()
		root := t.TempDir() + "/store"
		open := func() memorytest.Backend {
			d, err := memory.NewDir(root)
			if err != nil {
				t.Fatal(err)
			}
			return memorytest.Backend{Blobs: d, Heads: d}
		}
		b := open()
		// A second Dir on the same root has its own in-process locks, as
		// another process would: the file lock alone must serialize swaps.
		b.Other = open
		return b
	})
}

func newObjstoreBlobs(tb testing.TB, st objstore.Store) *memory.ObjstoreBlobs {
	tb.Helper()
	o, err := memory.NewObjstoreBlobs(st)
	if err != nil {
		tb.Fatal(err)
	}
	return o
}

func TestConformanceObjstore(t *testing.T) {
	t.Parallel()
	memorytest.Run(t, func(t *testing.T) memorytest.Backend {
		t.Helper()
		local, err := objstore.NewLocal(t.TempDir() + "/objects")
		if err != nil {
			t.Fatal(err)
		}
		return memorytest.Backend{Blobs: newObjstoreBlobs(t, local), Heads: newDir(t)}
	})
}

func newSQL(tb testing.TB) *memory.SQL {
	tb.Helper()
	db := sqlitetest.Open(tb)
	s, err := memory.NewSQL(db.Write())
	if err != nil {
		tb.Fatal(err)
	}
	if err := s.CreateTables(tb.Context()); err != nil {
		tb.Fatal(err)
	}
	return s
}

func TestConformanceSQL(t *testing.T) {
	t.Parallel()
	memorytest.Run(t, func(t *testing.T) memorytest.Backend {
		t.Helper()
		db := sqlitetest.Open(t)
		s := sqlOver(t, db.Write())
		if err := s.CreateTables(t.Context()); err != nil {
			t.Fatal(err)
		}
		b := memorytest.Backend{Blobs: s, Heads: s}
		// sqlitedb's write pool has one connection, which would serialize
		// every statement; a second database handle on the same file makes
		// the conditional UPDATE race for real.
		b.Other = func() memorytest.Backend {
			db2, err := sqlitedb.Open(t.Context(), db.Path())
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = db2.Close() })
			s2 := sqlOver(t, db2.Write())
			return memorytest.Backend{Blobs: s2, Heads: s2}
		}
		return b
	})
}

func sqlOver(tb testing.TB, db *sql.DB) *memory.SQL {
	tb.Helper()
	s, err := memory.NewSQL(db)
	if err != nil {
		tb.Fatal(err)
	}
	return s
}
