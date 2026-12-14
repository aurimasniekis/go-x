package memory_test

import (
	"testing"

	_ "modernc.org/sqlite"

	"github.com/aurimasniekis/go-x/llm/memory"
	"github.com/aurimasniekis/go-x/llm/memory/memorytest"
	"github.com/aurimasniekis/go-x/objstore"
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
		d := newDir(t)
		return memorytest.Backend{Blobs: d, Heads: d}
	})
}

func TestConformanceObjstore(t *testing.T) {
	t.Parallel()
	memorytest.Run(t, func(t *testing.T) memorytest.Backend {
		t.Helper()
		local, err := objstore.NewLocal(t.TempDir() + "/objects")
		if err != nil {
			t.Fatal(err)
		}
		return memorytest.Backend{Blobs: memory.NewObjstoreBlobs(local), Heads: newDir(t)}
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
		s := newSQL(t)
		return memorytest.Backend{Blobs: s, Heads: s}
	})
}
