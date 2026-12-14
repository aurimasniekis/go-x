package memory_test

import (
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/llm/memory"
)

func TestMaintainGraceAndAge(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	m := memory.NewMemory()
	st, err := memory.New(m, m, memory.WithClock(func() time.Time { return now }))
	if err != nil {
		t.Fatal(err)
	}
	head := ""
	for i := range 6 {
		r := commit(t, st, head, put("n.md", fmt.Sprintf("v%d\n", i)))
		head = r.Revision
		now = now.Add(24 * time.Hour)
	}
	c := st.Collection(demo)
	// Revisions are 6..1 days old; keep two days' worth.
	rep, err := c.Maintain(ctx, memory.Retention{KeepDays: 2})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Revisions != 2 || rep.Squashed != 4 || rep.Deleted != 0 || rep.Pending == 0 {
		t.Fatalf("first Maintain = %+v", rep)
	}
	pending := rep.Pending
	// Within the grace period nothing is deleted and the pending list stays.
	now = now.Add(time.Hour)
	rep, err = c.Maintain(ctx, memory.Retention{KeepDays: 2})
	if err != nil || rep.Deleted != 0 || rep.Pending != pending {
		t.Fatalf("Maintain within grace = %+v, %v", rep, err)
	}
	now = now.Add(memory.DefaultGrace)
	rep, err = c.Maintain(ctx, memory.Retention{KeepDays: 2})
	if err != nil || rep.Deleted != pending || rep.Pending == 0 {
		// The previous maintenance state is the one new pending object.
		t.Fatalf("Maintain after grace = %+v, %v", rep, err)
	}
	if got := files(t, st)["n.md"]; got != "v5\n" {
		t.Fatalf("content after maintenance = %q", got)
	}
	// A session based on a dropped revision still commits.
	if _, err := st.Commit(ctx, demo, head, []memory.Change{put("other.md", "o\n")}, memory.Meta{}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Maintain(ctx, memory.Retention{KeepDays: -1}); !errors.Is(err, memory.ErrInvalidOption) {
		t.Fatalf("negative retention: %v", err)
	}
}

func TestMaintainKeepsAllByDefault(t *testing.T) {
	t.Parallel()
	st := newStore(t)
	r := commit(t, st, "", put("a.md", "1\n"))
	commit(t, st, r.Revision, put("a.md", "2\n"))
	rep, err := st.Collection(demo).Maintain(t.Context(), memory.Retention{})
	if err != nil || rep.Revisions != 2 || rep.Squashed != 0 {
		t.Fatalf("Maintain = %+v, %v", rep, err)
	}
	rep, err = st.Collection(demo).Maintain(t.Context(), memory.Retention{KeepRevisions: 1, Grace: -1})
	if err != nil || rep.Revisions != 1 || rep.Squashed != 1 || rep.Deleted == 0 {
		t.Fatalf("Maintain without history = %+v, %v", rep, err)
	}
}

// noList hides the BlobLister of a backend.
type noList struct{ b memory.Blobs }

func (n noList) Put(ctx contextT, s memory.Scope, h [32]byte, d []byte) error {
	return n.b.Put(ctx, s, h, d)
}

func (n noList) Get(ctx contextT, s memory.Scope, h [32]byte) ([]byte, error) {
	return n.b.Get(ctx, s, h)
}

func TestMaintainWithoutLister(t *testing.T) {
	t.Parallel()
	m := memory.NewMemory()
	st, err := memory.New(noList{m}, m)
	if err != nil {
		t.Fatal(err)
	}
	r := commit(t, st, "", put("a.md", "1\n"))
	commit(t, st, r.Revision, put("a.md", "2\n"))
	rep, err := st.Collection(demo).Maintain(t.Context(), memory.Retention{KeepRevisions: 1})
	if err != nil || rep.Collected || rep.Squashed != 1 {
		t.Fatalf("Maintain = %+v, %v", rep, err)
	}
}
