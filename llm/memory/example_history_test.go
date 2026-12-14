package memory_test

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/aurimasniekis/go-x/llm/memory"
)

// historyStore returns a store with three revisions of one collection.
func historyStore() (*memory.Store, memory.Scope, []string) {
	ctx := context.Background()
	m := memory.NewMemory()
	store, _ := memory.New(m, m)
	scope := memory.MustParseScope("demo")
	var revs []string
	head := ""
	for _, ch := range [][]memory.Change{
		{{Op: memory.OpPut, Path: "a.md", Data: []byte("a1\n")}},
		{{Op: memory.OpPut, Path: "a.md", Data: []byte("a2\n")}, {Op: memory.OpPut, Path: "b.md", Data: []byte("b\n")}},
		{{Op: memory.OpDelete, Path: "b.md"}},
	} {
		res, _ := store.Commit(ctx, scope, head, ch, memory.Meta{Reason: fmt.Sprintf("step %d", len(revs)+1)})
		head = res.Revision
		revs = append(revs, head)
	}
	return store, scope, revs
}

// The history of one file, newest first.
func ExampleCollection_Log() {
	store, scope, _ := historyStore()
	log, _ := store.Collection(scope).Log(context.Background(), "a.md", 0)
	for i := range log {
		fmt.Println(log[i].Reason, log[i].Changes)
	}
	// Output:
	// step 2 [{put a.md} {put b.md}]
	// step 1 [{put a.md}]
}

// What changed between two revisions.
func ExampleCollection_Diff() {
	store, scope, revs := historyStore()
	diff, _ := store.Collection(scope).Diff(context.Background(), revs[0], revs[2])
	for _, d := range diff {
		fmt.Println(d.Op, d.Path)
	}
	// Output: modify a.md
}

// Restore a file as it was at an older revision, as a new commit.
func ExampleCollection_Revert() {
	ctx := context.Background()
	store, scope, revs := historyStore()
	c := store.Collection(scope)
	if _, err := c.Revert(ctx, revs[1], "b.md", memory.Meta{}); err != nil {
		panic(err)
	}
	data, _ := c.ReadFile(ctx, "", "b.md")
	last, _ := c.Revision(ctx, "")
	fmt.Print(string(data))
	fmt.Println(strings.HasPrefix(last.Reason, "revert b.md to "))
	// Output:
	// b
	// true
}

// Two sessions changed the same lines: one version is kept as a conflict
// sibling for someone (or a later dream) to reconcile.
func ExampleCollection_Conflicts() {
	ctx := context.Background()
	m := memory.NewMemory()
	store, _ := memory.New(m, m)
	scope := memory.MustParseScope("demo")
	base, _ := store.Commit(ctx, scope, "", []memory.Change{{Op: memory.OpPut, Path: "plan.md", Data: []byte("ship friday\n")}}, memory.Meta{})
	_, _ = store.Commit(ctx, scope, base.Revision, []memory.Change{{Op: memory.OpPut, Path: "plan.md", Data: []byte("ship monday\n")}}, memory.Meta{Session: "alice"})
	_, _ = store.Commit(ctx, scope, base.Revision, []memory.Change{{Op: memory.OpPut, Path: "plan.md", Data: []byte("ship tuesday\n")}}, memory.Meta{Session: "bob"})
	open, _ := store.Collection(scope).Conflicts(ctx)
	for i := range open {
		fmt.Printf("%s conflicts with %s: %s", open[i].Path, open[i].Conflict, open[i].Body)
	}
	// Output: plan~bob.md conflicts with plan.md: ship tuesday
}

// Checkout returns a revision's files; content the caller already has
// (by hash) comes without data.
func ExampleStore_Checkout() {
	ctx := context.Background()
	m := memory.NewMemory()
	store, _ := memory.New(m, m)
	scope := memory.MustParseScope("demo")
	_, _ = store.Commit(ctx, scope, "", []memory.Change{
		{Op: memory.OpPut, Path: "a.md", Data: []byte("a\n")},
		{Op: memory.OpPut, Path: "b.md", Data: []byte("b\n")},
	}, memory.Meta{})
	first, _ := store.Checkout(ctx, scope, "", nil)
	again, _ := store.Checkout(ctx, scope, "", []string{first.Files[0].Blob})
	for _, f := range again.Files {
		fmt.Printf("%s %d bytes, data sent: %v\n", f.Path, f.Size, f.Data != nil)
	}
	// Output:
	// a.md 2 bytes, data sent: false
	// b.md 2 bytes, data sent: true
}

// OpenSession works against any Repository: a Store, or a remote client
// from package remote.
func ExampleOpenSession() {
	ctx := context.Background()
	m := memory.NewMemory()
	store, _ := memory.New(m, m)
	var repo memory.Repository = store
	scope := memory.MustParseScope("agent/alice")
	s, err := memory.OpenSession(ctx, repo, memory.SessionSpec{ID: "run-1", Mounts: []memory.Mount{{Scope: scope, Write: true}}})
	if err != nil {
		panic(err)
	}
	_ = s.Write(scope, &memory.Note{Path: "todo.md", Body: "write the report\n"})
	res, _ := s.Commit(ctx, "done for today")
	fmt.Println(len(res), "commit")
	n, _ := s.Read(scope, "todo.md")
	fmt.Print(n.Body)
	// Output:
	// 1 commit
	// write the report
}

// With [memory.WithRejectStale], a session's commit is rejected when a file it changed was changed in the
// collection since the session read it. ReadHead shows the current version;
// after redoing the change, Resolve tells the session its file is based on
// it, and the commit goes through.
func ExampleSession_Resolve() {
	ctx := context.Background()
	m := memory.NewMemory()
	store, _ := memory.New(m, m, memory.WithRejectStale())
	scope := memory.MustParseScope("demo")
	first, _ := store.Commit(ctx, scope, "", []memory.Change{{Op: memory.OpPut, Path: "plan.md", Data: []byte("ship friday\n")}}, memory.Meta{})

	s, _ := store.OpenSession(ctx, memory.SessionSpec{ID: "bob", Mounts: []memory.Mount{{Scope: scope, Write: true}}})
	_ = s.Write(scope, &memory.Note{Path: "plan.md", Body: "ship tuesday\n"})

	// Meanwhile another writer changed the plan.
	_, _ = store.Commit(ctx, scope, first.Revision, []memory.Change{{Op: memory.OpPut, Path: "plan.md", Data: []byte("ship monday\n")}}, memory.Meta{Session: "alice"})

	_, err := s.Commit(ctx, "plan")
	fmt.Println("conflict:", errors.Is(err, memory.ErrConflict))
	theirs, _ := s.ReadHead(ctx, scope, "plan.md")
	_ = s.Write(scope, &memory.Note{Path: "plan.md", Body: strings.TrimSpace(theirs.Body) + ", maybe tuesday\n"})
	_ = s.Resolve(ctx, scope, "plan.md")
	_, err = s.Commit(ctx, "plan")
	data, _ := store.Collection(scope).ReadFile(ctx, "", "plan.md")
	fmt.Printf("retry: %v\n%s", err, data)
	// Output:
	// conflict: true
	// retry: <nil>
	// ship monday, maybe tuesday
}
