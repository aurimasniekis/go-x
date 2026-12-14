package memory_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/aurimasniekis/go-x/llm/memory"
	"github.com/aurimasniekis/go-x/objstore"
)

// A store over the in-memory backend: commit notes, then read them back.
func Example() {
	ctx := context.Background()
	m := memory.NewMemory()
	store, err := memory.New(m, m)
	if err != nil {
		panic(err)
	}
	scope := memory.MustParseScope("project/demo/role/planner")
	note := &memory.Note{Path: "release-order.md", Description: "Release the sibling first", Type: "feedback", Body: "Release the depended-on module first.\n"}
	res, err := store.Commit(ctx, scope, "", []memory.Change{
		{Op: memory.OpPut, Path: note.Path, Data: note.Marshal()},
	}, memory.Meta{Author: "alice", Reason: "learned"})
	if err != nil {
		panic(err)
	}
	got, err := store.Collection(scope).Read(ctx, res.Revision, "release-order.md")
	if err != nil {
		panic(err)
	}
	fmt.Println(got.Name, "-", got.Description)
	// Output: release-order - Release the sibling first
}

// Two writers start from the same revision, like two clones of a git
// repository. The first push wins; the second is rejected with ErrConflict
// carrying the current version, re-reads, redoes its change and commits
// again. Nothing is merged and no sibling note is created.
func ExampleStore_Commit() {
	ctx := context.Background()
	m := memory.NewMemory()
	store, _ := memory.New(m, m)
	scope := memory.MustParseScope("demo")
	base, _ := store.Commit(ctx, scope, "", []memory.Change{
		{Op: memory.OpPut, Path: "facts.md", Data: []byte("one\n")},
	}, memory.Meta{})

	_, _ = store.Commit(ctx, scope, base.Revision, []memory.Change{
		{Op: memory.OpPut, Path: "facts.md", Data: []byte("one\nfrom alice\n")},
	}, memory.Meta{Session: "alice"})
	_, err := store.Commit(ctx, scope, base.Revision, []memory.Change{
		{Op: memory.OpPut, Path: "facts.md", Data: []byte("one\nfrom bob\n")},
	}, memory.Meta{Session: "bob"})
	fmt.Println("conflict:", errors.Is(err, memory.ErrConflict))

	// Re-read at the revision the error names, redo the change, retry.
	if ce, ok := errors.AsType[*memory.ConflictError](err); ok {
		cur, _ := store.Collection(scope).ReadFile(ctx, ce.Revision, "facts.md")
		_, err = store.Commit(ctx, scope, ce.Revision, []memory.Change{
			{Op: memory.OpPut, Path: "facts.md", Data: append(cur, "from bob\n"...)},
		}, memory.Meta{Session: "bob"})
	}
	data, _ := store.Collection(scope).ReadFile(ctx, "", "facts.md")
	fmt.Printf("retry: %v\n%s", err, data)
	// Output:
	// conflict: true
	// retry: <nil>
	// one
	// from alice
	// from bob
}

// A session in API-only mode: read, change and commit without a folder.
func ExampleStore_OpenSession() {
	ctx := context.Background()
	m := memory.NewMemory()
	store, _ := memory.New(m, m)
	scope := memory.MustParseScope("agent/alice")

	s, err := store.OpenSession(ctx, memory.SessionSpec{
		ID:     "run-1",
		Mounts: []memory.Mount{{Scope: scope, Write: true}},
	})
	if err != nil {
		panic(err)
	}
	_ = s.Write(scope, &memory.Note{Path: "user.md", Description: "Prefers short answers", Body: "Keep replies short.\n"})
	results, err := s.Commit(ctx, "idle")
	if err != nil {
		panic(err)
	}
	fmt.Println(len(results), "commit")
	if err := s.Close(ctx); err != nil {
		panic(err)
	}
	// Output: 1 commit
}

// A session folder: the agent edits plain files; Commit picks them up and
// refreshes the folder, including the generated MEMORY.md.
func ExampleStore_OpenSession_folder() {
	ctx := context.Background()
	tmp, _ := os.MkdirTemp("", "memory-example")
	defer func() { _ = os.RemoveAll(tmp) }()
	m := memory.NewMemory()
	store, _ := memory.New(m, m)
	scope := memory.MustParseScope("project/demo")

	s, err := store.OpenSession(ctx, memory.SessionSpec{
		ID:       "run-2",
		Dir:      filepath.Join(tmp, "work"),
		StateDir: filepath.Join(tmp, "state"),
		Mounts:   []memory.Mount{{Scope: scope, Write: true, Name: "memory"}},
	})
	if err != nil {
		panic(err)
	}
	dir := s.Path(scope)
	_ = os.WriteFile(filepath.Join(dir, "build.md"), []byte("---\ndescription: How to build\n---\nRun make check.\n"), 0o600)
	if _, err := s.Commit(ctx, "idle"); err != nil {
		panic(err)
	}
	index, _ := os.ReadFile(filepath.Join(dir, memory.IndexFile))
	fmt.Print(strings.SplitAfter(string(index), "## Notes\n\n")[1])
	if err := s.Close(ctx); err != nil {
		panic(err)
	}
	// Output: - [build](build.md) — How to build
}

// Parsing keeps unknown frontmatter keys and comments; Marshal rewrites only
// what changed.
func ExampleParseNote() {
	src := "---\nname: build # slug\ndescription: How to build\nowner: team-a\n---\nRun make check.\n"
	n, err := memory.ParseNote("build.md", []byte(src))
	if err != nil {
		panic(err)
	}
	n.Tags = []string{"ci"}
	fmt.Print(string(n.Marshal()))
	// Output:
	// ---
	// name: build # slug
	// description: How to build
	// owner: team-a
	// tags: [ci]
	// ---
	// Run make check.
}

// Render turns an index into the text a host puts into a prompt.
func ExampleRender() {
	ctx := context.Background()
	m := memory.NewMemory()
	store, _ := memory.New(m, m)
	scope := memory.MustParseScope("demo")
	_, _ = store.Commit(ctx, scope, "", []memory.Change{
		{Op: memory.OpPut, Path: "rules.md", Data: []byte("---\npinned: true\n---\nNever push to main.\n")},
		{Op: memory.OpPut, Path: "tips.md", Data: []byte("# Run make fix before make check\n")},
	}, memory.Meta{})
	ix, _ := store.Collection(scope).Index(ctx, "")
	fmt.Print(memory.Render(ix, memory.RenderOptions{Preamble: "-"}))
	// Output:
	// # Memory
	//
	// ## Pinned
	//
	// ### rules (rules.md)
	//
	// Never push to main.
	//
	// ## Notes
	//
	// - [tips](tips.md) — Run make fix before make check
}

// Maintain keeps the newest revisions and collects what nothing references.
func ExampleCollection_Maintain() {
	ctx := context.Background()
	m := memory.NewMemory()
	store, _ := memory.New(m, m)
	scope := memory.MustParseScope("demo")
	head := ""
	for i := range 5 {
		r, _ := store.Commit(ctx, scope, head, []memory.Change{
			{Op: memory.OpPut, Path: "n.md", Data: fmt.Appendf(nil, "version %d\n", i)},
		}, memory.Meta{})
		head = r.Revision
	}
	rep, err := store.Collection(scope).Maintain(ctx, memory.Retention{KeepRevisions: 2, Grace: -1})
	if err != nil {
		panic(err)
	}
	fmt.Println("kept", rep.Revisions, "squashed", rep.Squashed)
	// Output: kept 2 squashed 3
}

// Dir stores collections in a private local directory; several processes on
// one host can share it.
func ExampleNewDir() {
	tmp, _ := os.MkdirTemp("", "memory-dir")
	defer func() { _ = os.RemoveAll(tmp) }()
	d, err := memory.NewDir(filepath.Join(tmp, "memory"))
	if err != nil {
		panic(err)
	}
	store, _ := memory.New(d, d)
	_, err = store.Commit(context.Background(), memory.MustParseScope("demo"), "", []memory.Change{
		{Op: memory.OpPut, Path: "a.md", Data: []byte("a\n")},
	}, memory.Meta{})
	fmt.Println(err)
	// Output: <nil>
}

// Content in an object store (local or S3), heads in a Dir: object stores
// have no compare-and-swap.
func ExampleNewObjstoreBlobs() {
	tmp, _ := os.MkdirTemp("", "memory-obj")
	defer func() { _ = os.RemoveAll(tmp) }()
	local, _ := objstore.NewLocal(filepath.Join(tmp, "objects"))
	heads, _ := memory.NewDir(filepath.Join(tmp, "heads"))
	blobs, _ := memory.NewObjstoreBlobs(local)
	store, _ := memory.New(blobs, heads)
	_, err := store.Commit(context.Background(), memory.MustParseScope("demo"), "", []memory.Change{
		{Op: memory.OpPut, Path: "a.md", Data: []byte("a\n")},
	}, memory.Meta{})
	fmt.Println(err)
	// Output: <nil>
}

// The SQL backend works with any database/sql driver; here SQLite.
func ExampleNewSQL() {
	tmp, _ := os.MkdirTemp("", "memory-sql")
	defer func() { _ = os.RemoveAll(tmp) }()
	db, err := sql.Open("sqlite", filepath.Join(tmp, "memory.db"))
	if err != nil {
		panic(err)
	}
	defer func() { _ = db.Close() }()
	db.SetMaxOpenConns(1)
	ctx := context.Background()
	backend, _ := memory.NewSQL(db, memory.WithSQLDialect(memory.DialectSQLite()))
	if err := backend.CreateTables(ctx); err != nil {
		panic(err)
	}
	store, _ := memory.New(backend, backend)
	res, _ := store.Commit(ctx, memory.MustParseScope("demo"), "", []memory.Change{
		{Op: memory.OpPut, Path: "a.md", Data: []byte("a\n")},
	}, memory.Meta{})
	head, _ := store.Collection(memory.MustParseScope("demo")).Head(ctx)
	fmt.Println(head == res.Revision)
	// Output: true
}
