package memory_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/fsguard"
	"github.com/aurimasniekis/go-x/llm/memory"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

// flakyHeads makes the first n swaps lose.
type flakyHeads struct {
	*memory.Memory
	n int
}

func (f *flakyHeads) Swap(ctx context.Context, sc memory.Scope, old, next string) error {
	if f.n > 0 {
		f.n--
		return memory.ErrHeadMoved
	}
	return f.Memory.Swap(ctx, sc, old, next)
}

func TestLoggerAndRetries(t *testing.T) {
	t.Parallel()
	var buf bytes.Buffer
	m := memory.NewMemory()
	st, err := memory.New(m, &flakyHeads{Memory: m, n: 2},
		memory.WithLogger(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: slog.LevelDebug}))),
		memory.WithIndexOptions(memory.RenderOptions{Title: "X"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Commit(t.Context(), demo, "", []memory.Change{put("a.md", "secret-free content\n")}, memory.Meta{}); err != nil {
		t.Fatal(err)
	}
	if strings.Count(buf.String(), "head moved") != 2 || strings.Contains(buf.String(), "secret-free") {
		t.Fatalf("log = %q", buf.String())
	}
	if got := st.Collection(demo).Scope(); got.String() != demo.String() {
		t.Fatalf("Scope = %v", got)
	}
}

func TestSQLOptions(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t)
	if _, err := memory.NewSQL(nil); !errors.Is(err, memory.ErrInvalidOption) {
		t.Fatalf("nil db: %v", err)
	}
	if _, err := memory.NewSQL(db.Write(), memory.WithSQLTablePrefix("bad-prefix")); !errors.Is(err, memory.ErrInvalidOption) {
		t.Fatalf("bad prefix: %v", err)
	}
	if _, err := memory.NewSQL(db.Write(), memory.WithSQLDialect(memory.SQLDialect{})); !errors.Is(err, memory.ErrInvalidOption) {
		t.Fatalf("empty dialect: %v", err)
	}
	pg, err := memory.NewSQL(db.Write(), memory.WithSQLDialect(memory.DialectPostgres()), memory.WithSQLTablePrefix("m_"))
	if err != nil {
		t.Fatal(err)
	}
	if s := strings.Join(pg.Schema(), ";"); !strings.Contains(s, "m_blobs") || !strings.Contains(s, "BYTEA") {
		t.Fatalf("schema = %s", s)
	}
	if !strings.Contains(strings.Join(must(memory.NewSQL(db.Write(), memory.WithSQLDialect(memory.DialectMySQL()))).Schema(), ";"), "LONGBLOB") {
		t.Fatal("MySQL schema")
	}
	// The Postgres placeholders are rejected by SQLite, which shows they
	// were rewritten.
	if _, err := pg.Head(t.Context(), demo); err == nil {
		t.Fatal("Postgres placeholders ran on SQLite")
	}
	sq := newSQL(t)
	if _, err := sq.Head(t.Context(), memory.Scope{}); !errors.Is(err, memory.ErrInvalidScope) {
		t.Fatalf("empty scope: %v", err)
	}
	if err := sq.Swap(t.Context(), demo, "", ""); !errors.Is(err, memory.ErrInvalidOption) {
		t.Fatalf("empty next: %v", err)
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestDirBackend(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	if _, err := memory.NewDir(""); !errors.Is(err, memory.ErrInvalidOption) {
		t.Fatalf("empty root: %v", err)
	}
	loose := filepath.Join(t.TempDir(), "loose")
	if err := os.Mkdir(loose, 0o755); err != nil { //nolint:gosec // G301: the test needs a non-private directory
		t.Fatal(err)
	}
	if err := os.Chmod(loose, 0o755); err != nil { //nolint:gosec // G302: the test needs a non-private directory
		t.Fatal(err)
	}
	if _, err := memory.NewDir(loose); !errors.Is(err, fsguard.ErrNotPrivate) {
		t.Fatalf("loose root: %v", err)
	}
	if _, err := memory.NewDir(filepath.Join(t.TempDir(), "d"), memory.WithDirClock(nil)); !errors.Is(err, memory.ErrInvalidOption) {
		t.Fatalf("nil clock: %v", err)
	}
	root := filepath.Join(t.TempDir(), "d")
	d, err := memory.NewDir(root, memory.WithDirClock(clock.System()))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := d.Head(ctx, memory.Scope{".."}); !errors.Is(err, memory.ErrInvalidScope) {
		t.Fatalf("traversal scope: %v", err)
	}
	data := []byte("x")
	sum := sha([]byte("x"))
	if err := d.Put(ctx, demo, sum, data); err != nil {
		t.Fatal(err)
	}
	// A corrupted file is detected on read.
	h := hexSum("x")
	p := filepath.Join(append([]string{root}, append(demo, ".blobs", h[:2], h)...)...)
	if err := os.WriteFile(p, []byte("y"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Get(ctx, demo, sum); !errors.Is(err, memory.ErrCorrupt) {
		t.Fatalf("corrupt blob: %v", err)
	}
	// Stray files in the blob directory are not listed.
	if err := os.WriteFile(filepath.Join(filepath.Dir(p), "tmp-file"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, err := range d.List(ctx, demo) {
		if err != nil {
			t.Fatal(err)
		}
		n++
	}
	if n != 1 {
		t.Fatalf("List yielded %d sums", n)
	}
	// Another holder of the lock makes Swap wait until the context ends.
	lock, err := fsguard.AcquireLock(filepath.Join(append([]string{root}, append(demo, ".head.lock")...)...))
	if err != nil {
		t.Fatal(err)
	}
	cctx, cancel := context.WithCancel(ctx)
	go func() {
		<-cctx.Done()
	}()
	cancel()
	if err := d.Swap(cctx, demo, "", strings.Repeat("a", 64)); err == nil {
		t.Fatal("Swap succeeded while another process held the lock")
	}
	_ = lock.Close()
}

func sha(b []byte) [32]byte {
	var out [32]byte
	h := hexSum(string(b))
	for i := range out {
		out[i] = fromHex(h[2*i])<<4 | fromHex(h[2*i+1])
	}
	return out
}

func fromHex(c byte) byte {
	if c >= 'a' {
		return c - 'a' + 10
	}
	return c - '0'
}

func TestSessionStoredIndex(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	d := newDir(t)
	st, err := memory.New(d, d, memory.WithStoredIndex(memory.RenderOptions{Title: "Stored"}))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.Commit(ctx, role, "", []memory.Change{put("a.md", "a\n")}, memory.Meta{}); err != nil {
		t.Fatal(err)
	}
	sp := spec(t, "stored")
	sp.Mounts = sp.Mounts[:1]
	s, err := st.OpenSession(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	ix := filepath.Join(s.Path(role), memory.IndexFile)
	if !strings.HasPrefix(readFile(t, ix), "# Stored") {
		t.Fatalf("index = %q", readFile(t, ix))
	}
	writeFile(t, filepath.Join(s.Path(role), "b.md"), "b\n")
	if _, err := s.Commit(ctx, "c"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(readFile(t, ix), "- [b](b.md)") || s.ID() != "stored" {
		t.Fatalf("index after commit = %q", readFile(t, ix))
	}
	if err := s.Close(ctx); err != nil {
		t.Fatal(err)
	}
}
