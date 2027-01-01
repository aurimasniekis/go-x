package revisions_test

import (
	"context"
	"errors"
	"math"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/policy/revisions"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

func TestAppendAndRead(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	ctx := t.Context()
	content := []byte("v1")
	r, err := s.Append(ctx, revisions.Draft{Name: "mail/welcome", Content: content, Author: "alice", Note: "first"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	content[0] = 'x' // the caller's slice is not kept
	want := revisions.Revision{
		Name: "mail/welcome", Number: 1, Content: []byte("v1"), Author: "alice", Note: "first", CreatedAt: epoch,
		// sha256 of "v1"
		Digest: "sha256:3bfc269594ef649228e9a74bab00f042efc91d5acc6fbee31a382e80d42388fe",
	}
	got, err := s.Get(ctx, "mail/welcome", 1)
	if err != nil {
		t.Fatal(err)
	}
	for _, have := range []revisions.Revision{r, got} {
		if !equal(have, want) {
			t.Errorf("revision = %+v, want %+v", have, want)
		}
	}
	// Appending does not activate.
	wantActive(t, s, "mail/welcome", 0, 0)
	if r := add(t, s, "mail/welcome", "v2"); r.Number != 2 {
		t.Errorf("number = %d, want 2", r.Number)
	}
	if r := add(t, s, "Mail/welcome", "other"); r.Number != 1 {
		t.Errorf("names are case-sensitive: number = %d, want 1", r.Number)
	}
	if _, err := s.Get(ctx, "mail/welcome", 3); !errors.Is(err, revisions.ErrNotFound) {
		t.Errorf("Get missing: %v", err)
	}
	if n, err := s.Latest(ctx, "unknown"); n != 0 || err != nil {
		t.Errorf("Latest unknown = %d, %v", n, err)
	}
}

func equal(a, b revisions.Revision) bool {
	return a.Name == b.Name && a.Number == b.Number && a.Digest == b.Digest && slices.Equal(a.Content, b.Content) &&
		(a.Content == nil) == (b.Content == nil) && a.Author == b.Author && a.Note == b.Note && a.CreatedAt.Equal(b.CreatedAt)
}

func TestEmptyContent(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	r, err := s.Append(t.Context(), revisions.Draft{Name: "a"}, 0)
	if err != nil {
		t.Fatal(err)
	}
	activate(t, s, "a", 1, 0)
	got, err := s.Get(t.Context(), "a", 1)
	if err != nil {
		t.Fatal(err)
	}
	active, _, err := s.Active(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}
	for _, have := range [][]byte{r.Content, got.Content, active.Content} {
		if have == nil || len(have) != 0 {
			t.Errorf("content = %#v, want empty", have)
		}
	}
}

func TestAppendConflict(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	add(t, s, "a", "v1")
	add(t, s, "a", "v2")
	for _, c := range []struct {
		name   string
		doc    string
		expect int64
	}{
		{"none expected", "a", 0},
		{"behind", "a", 1},
		{"ahead", "a", 3},
		{"unknown name", "b", 1},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, err := s.Append(t.Context(), revisions.Draft{Name: c.doc, Content: []byte("x")}, c.expect)
			if !errors.Is(err, revisions.ErrConflict) {
				t.Fatalf("err = %v, want ErrConflict", err)
			}
		})
	}
	t.Cleanup(func() {
		if n, err := s.Latest(context.Background(), "a"); n != 2 || err != nil {
			t.Errorf("Latest = %d, %v; want 2", n, err)
		}
	})
}

func TestInvalidArguments(t *testing.T) {
	t.Parallel()
	s, db := newStore(t)
	add(t, s, "a", "v1")
	ctx := t.Context()
	appendDraft := func(d revisions.Draft, expect int64) error {
		_, err := s.Append(ctx, d, expect)
		return err
	}
	activation := func(a revisions.Activation, v revisions.Validator) error {
		_, err := s.Activate(ctx, a, v)
		return err
	}
	long := strings.Repeat("a", 128)
	for name, err := range map[string]error{
		"empty name":      appendDraft(revisions.Draft{}, 0),
		"space in name":   appendDraft(revisions.Draft{Name: "a b"}, 0),
		"leading dot":     appendDraft(revisions.Draft{Name: ".a"}, 0),
		"long name":       appendDraft(revisions.Draft{Name: long + "a"}, 0),
		"long author":     appendDraft(revisions.Draft{Name: "b", Author: strings.Repeat("a", revisions.MaxAuthorSize+1)}, 0),
		"bad author":      appendDraft(revisions.Draft{Name: "b", Author: "\xff"}, 0),
		"long note":       appendDraft(revisions.Draft{Name: "b", Note: strings.Repeat("a", revisions.MaxNoteSize+1)}, 0),
		"bad note":        appendDraft(revisions.Draft{Name: "b", Note: "\xff"}, 0),
		"negative latest": appendDraft(revisions.Draft{Name: "b"}, -1),
		"nil validator":   activation(revisions.Activation{Name: "a", Number: 1}, nil),
		"negative active": activation(revisions.Activation{Name: "a", Number: 1, ExpectActive: -1}, accept),
		"number zero":     activation(revisions.Activation{Name: "a"}, accept),
		"sequence":        activation(revisions.Activation{Name: "a", Number: 1, MinSequence: math.MaxInt64 + 1}, accept),
		"activate name":   activation(revisions.Activation{Number: 1}, accept),
		"get name":        second(s.Get(ctx, "", 1)),
		"latest name":     second(s.Latest(ctx, "")),
		"list name":       second(s.List(ctx, "", revisions.ListOptions{})),
		"list before":     second(s.List(ctx, "a", revisions.ListOptions{Before: -1})),
		"list limit":      second(s.List(ctx, "a", revisions.ListOptions{Limit: -1})),
		"list too many":   second(s.List(ctx, "a", revisions.ListOptions{Limit: revisions.MaxListLimit + 1})),
		"prune name":      second(s.Prune(ctx, "", 1)),
		"prune keep":      second(s.Prune(ctx, "a", 0)),
		"active name":     third(s.Active(ctx, "")),
		"load name":       third(s.Load(ctx, "", revisions.Head{Sequence: 1})),
		"get nil q":       second(s.GetTx(ctx, nil, "a", 1)),
		"latest nil q":    second(s.LatestTx(ctx, nil, "a")),
		"active nil q":    third(s.ActiveTx(ctx, nil, "a")),
		"append nil q":    second(s.AppendTx(ctx, nil, revisions.Draft{Name: "b"}, 0)),
		"append pool":     second(s.AppendTx(ctx, db.Write(), revisions.Draft{Name: "b"}, 0)),
		"activate pool":   second(s.ActivateTx(ctx, db.Write(), revisions.Activation{Name: "a", Number: 1}, accept)),
		"activate nil q":  second(s.ActivateTx(ctx, nil, revisions.Activation{Name: "a", Number: 1}, accept)),
		"prune pool":      second(s.PruneTx(ctx, db.Write(), "a", 1)),
		"nil db":          second(revisions.New(nil)),
		"install nil db":  revisions.Install(ctx, nil),
		"verify nil db":   revisions.Verify(ctx, nil),
		"zero size":       second(revisions.New(db, revisions.WithMaxContentSize(0))),
		"nil clock":       second(revisions.New(db, revisions.WithClock(nil))),
		"bad table":       second(revisions.New(db, revisions.WithTables(revisions.Tables{Heads: "a b"}))),
		"same tables":     second(revisions.SchemaFor(revisions.WithTables(revisions.Tables{Heads: "REVISIONS"}))),
		"install option":  revisions.Install(ctx, db, revisions.WithClock(nil)),
		"verify option":   revisions.Verify(ctx, db, revisions.WithClock(nil)),
	} {
		if !errors.Is(err, revisions.ErrInvalidOption) {
			t.Errorf("%s: err = %v, want ErrInvalidOption", name, err)
		}
	}
	// The longest allowed values, and a nil option, are accepted.
	d := revisions.Draft{Name: long, Author: long + long, Note: strings.Repeat("a", revisions.MaxNoteSize)}
	if err := appendDraft(d, 0); err != nil {
		t.Error(err)
	}
	if _, err := revisions.New(db, nil); err != nil {
		t.Error(err)
	}
	wantActive(t, s, "a", 0, 0)
}

func second[T any](_ T, err error) error { return err }

func third[T, U any](_ T, _ U, err error) error { return err }

func TestMaxContentSize(t *testing.T) {
	t.Parallel()
	s, db := newStore(t)
	add(t, s, "a", strings.Repeat("a", revisions.DefaultMaxContentSize))
	_, err := s.Append(t.Context(), revisions.Draft{Name: "a", Content: make([]byte, revisions.DefaultMaxContentSize+1)}, 1)
	if !errors.Is(err, revisions.ErrTooLarge) {
		t.Fatalf("default limit: %v", err)
	}
	small, err := revisions.New(db, revisions.WithMaxContentSize(2))
	if err != nil {
		t.Fatal(err)
	}
	add(t, small, "b", "12")
	if _, err := small.Append(t.Context(), revisions.Draft{Name: "b", Content: []byte("123")}, 1); !errors.Is(err, revisions.ErrTooLarge) {
		t.Fatalf("small limit: %v", err)
	}
	// A lower limit does not affect what is stored.
	activate(t, small, "a", 1, 0)
}

func TestList(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	for range revisions.DefaultListLimit + 2 {
		add(t, s, "a", "x")
	}
	add(t, s, "b", "x")
	numbers := func(page revisions.ListOptions) []int64 {
		rs, err := s.List(t.Context(), "a", page)
		if err != nil {
			t.Fatal(err)
		}
		out := []int64{}
		for _, r := range rs {
			if r.Content != nil || r.Name != "a" || r.Digest == "" || !r.CreatedAt.Equal(epoch) {
				t.Fatalf("listed %+v", r)
			}
			out = append(out, r.Number)
		}
		return out
	}
	if got := numbers(revisions.ListOptions{}); len(got) != revisions.DefaultListLimit || got[0] != 102 || got[99] != 3 {
		t.Errorf("default page = %v", got)
	}
	if got := numbers(revisions.ListOptions{Before: 3, Limit: 5}); !slices.Equal(got, []int64{2, 1}) {
		t.Errorf("page before 3 = %v", got)
	}
	if got := numbers(revisions.ListOptions{Limit: 2}); !slices.Equal(got, []int64{102, 101}) {
		t.Errorf("first page = %v", got)
	}
	if rs, err := s.List(t.Context(), "unknown", revisions.ListOptions{}); len(rs) != 0 || err != nil {
		t.Errorf("unknown = %v, %v", rs, err)
	}
}

func TestPruneKeepsActive(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name    string
		active  int64 // 0: nothing is active
		keep    int
		want    []int64
		deleted int64
	}{
		{"nothing active", 0, 2, []int64{5, 4}, 3},
		{"old active", 1, 2, []int64{5, 4, 1}, 2},
		{"middle active", 3, 1, []int64{5, 3}, 3},
		{"active among the newest", 5, 1, []int64{5}, 4},
		{"keep all", 2, 5, []int64{5, 4, 3, 2, 1}, 0},
		{"keep more than there are", 2, 100, []int64{5, 4, 3, 2, 1}, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s, _ := newStore(t)
			for range 5 {
				add(t, s, "a", "x")
				add(t, s, "other", "x")
			}
			if c.active > 0 {
				activate(t, s, "a", c.active, 0)
			}
			n, err := s.Prune(t.Context(), "a", c.keep)
			if err != nil || n != c.deleted {
				t.Fatalf("Prune = %d, %v; want %d", n, err, c.deleted)
			}
			for name, want := range map[string][]int64{"a": c.want, "other": {5, 4, 3, 2, 1}} {
				rs, err := s.List(t.Context(), name, revisions.ListOptions{})
				if err != nil {
					t.Fatal(err)
				}
				var got []int64
				for _, r := range rs {
					got = append(got, r.Number)
				}
				if !slices.Equal(got, want) {
					t.Errorf("%s = %v, want %v", name, got, want)
				}
			}
			if c.active > 0 {
				wantActive(t, s, "a", c.active, 1)
			}
			// Numbers are not reused.
			if r := add(t, s, "a", "y"); r.Number != 6 {
				t.Errorf("next number = %d, want 6", r.Number)
			}
		})
	}
}

// Latest does not go back even if every revision row is gone.
func TestNumbersNotReused(t *testing.T) {
	t.Parallel()
	s, db := newStore(t)
	add(t, s, "a", "x")
	exec(t, db, "DELETE FROM revisions")
	if r := add(t, s, "a", "y"); r.Number != 2 {
		t.Fatalf("number = %d, want 2", r.Number)
	}
}

func TestTxSeesOwnWrites(t *testing.T) {
	t.Parallel()
	s, db := newStore(t)
	ctx := t.Context()
	boom := errors.New("boom")
	err := db.Tx(ctx, "test", func(tx *sqlitedb.Tx) error {
		if _, err := s.AppendTx(ctx, tx, revisions.Draft{Name: "a", Content: []byte("v1")}, 0); err != nil {
			return err
		}
		add2, err := s.AppendTx(ctx, tx, revisions.Draft{Name: "a", Content: []byte("v2")}, 1)
		if err != nil {
			return err
		}
		if n, err := s.LatestTx(ctx, tx, "a"); n != add2.Number || err != nil {
			t.Errorf("LatestTx = %d, %v", n, err)
		}
		if r, err := s.GetTx(ctx, tx, "a", 1); string(r.Content) != "v1" || err != nil {
			t.Errorf("GetTx = %q, %v", r.Content, err)
		}
		if _, err := s.ActivateTx(ctx, tx, revisions.Activation{Name: "a", Number: 1}, accept); err != nil {
			return err
		}
		if r, h, err := s.ActiveTx(ctx, tx, "a"); r.Number != 1 || h.Sequence != 1 || err != nil {
			t.Errorf("ActiveTx = %d, %d, %v", r.Number, h.Sequence, err)
		}
		if n, err := s.PruneTx(ctx, tx, "a", 1); n != 0 || err != nil {
			t.Errorf("PruneTx = %d, %v", n, err)
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatal(err)
	}
	// Rolled back: nothing remains.
	if n, err := s.Latest(ctx, "a"); n != 0 || err != nil {
		t.Fatalf("Latest = %d, %v", n, err)
	}
	wantActive(t, s, "a", 0, 0)
}

func TestConcurrentWriters(t *testing.T) {
	t.Parallel()
	s, db := newStore(t, sqlitetest.TxMax(0))
	add(t, s, "a", "v1")
	// A second handle on the same file, as another process would have.
	other, err := sqlitedb.Open(t.Context(), db.Path())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	s2, err := revisions.New(other)
	if err != nil {
		t.Fatal(err)
	}
	stores := []*revisions.Store{s, s2}
	const writers = 8
	var wg sync.WaitGroup
	appends := make([]error, writers)
	activations := make([]error, writers)
	for i := range writers {
		wg.Go(func() {
			_, appends[i] = stores[i%2].Append(context.WithoutCancel(t.Context()), revisions.Draft{Name: "a"}, 1)
		})
		wg.Go(func() {
			_, activations[i] = stores[i%2].Activate(context.WithoutCancel(t.Context()), revisions.Activation{Name: "a", Number: 1}, accept)
		})
	}
	wg.Wait()
	for what, errs := range map[string][]error{"append": appends, "activate": activations} {
		won := 0
		for _, err := range errs {
			switch {
			case err == nil:
				won++
			case !errors.Is(err, revisions.ErrConflict):
				t.Errorf("%s: %v", what, err)
			}
		}
		if won != 1 {
			t.Errorf("%s: %d writers won, want 1", what, won)
		}
	}
	wantActive(t, s, "a", 1, 1)
}

func TestCorrupt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct{ name, query string }{
		{"changed content", "UPDATE revisions SET content = x'00'"},
		{"missing revision", "DELETE FROM revisions"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s, db := newStore(t)
			add(t, s, "a", "v1")
			activate(t, s, "a", 1, 0)
			exec(t, db, c.query)
			if _, _, err := s.Active(t.Context(), "a"); !errors.Is(err, revisions.ErrCorrupt) {
				t.Errorf("Active: %v", err)
			}
			if _, _, err := s.Load(t.Context(), "a", revisions.Head{}); !errors.Is(err, revisions.ErrCorrupt) {
				t.Errorf("Load: %v", err)
			}
		})
	}
	t.Run("get and activate", func(t *testing.T) {
		t.Parallel()
		s, db := newStore(t)
		add(t, s, "a", "v1")
		exec(t, db, "UPDATE revisions SET content = x'00'")
		if _, err := s.Get(t.Context(), "a", 1); !errors.Is(err, revisions.ErrCorrupt) {
			t.Errorf("Get: %v", err)
		}
		if _, err := s.Activate(t.Context(), revisions.Activation{Name: "a", Number: 1}, accept); !errors.Is(err, revisions.ErrCorrupt) {
			t.Errorf("Activate: %v", err)
		}
		wantActive(t, s, "a", 0, 0)
	})
	t.Run("missing head", func(t *testing.T) {
		t.Parallel()
		s, db := newStore(t)
		add(t, s, "a", "v1")
		exec(t, db, "DELETE FROM revision_heads")
		if _, err := s.Activate(t.Context(), revisions.Activation{Name: "a", Number: 1}, accept); !errors.Is(err, revisions.ErrCorrupt) {
			t.Errorf("Activate: %v", err)
		}
	})
}

// The tables refuse numbers and sequences that cannot be.
func TestChecks(t *testing.T) {
	t.Parallel()
	s, db := newStore(t)
	add(t, s, "a", "v1")
	activate(t, s, "a", 1, 0)
	for _, query := range []string{
		"UPDATE revisions SET number = 0",
		"UPDATE revision_heads SET latest = 0, active = NULL",
		"UPDATE revision_heads SET active = 0",
		"UPDATE revision_heads SET active = latest + 1",
		"UPDATE revision_heads SET sequence = -1",
	} {
		_, err := db.Write().ExecContext(t.Context(), query)
		if err == nil || !strings.Contains(err.Error(), "CHECK constraint failed") {
			t.Errorf("%s: %v", query, err)
		}
	}
}

// Tables made without the CHECK constraints can hold an impossible sequence.
func TestImpossibleSequence(t *testing.T) {
	t.Parallel()
	for _, sequence := range []int64{-5, 0} {
		t.Run(strconv.FormatInt(sequence, 10), func(t *testing.T) {
			t.Parallel()
			s, db := newStore(t)
			add(t, s, "a", "v1")
			held := activate(t, s, "a", 1, 0)
			exec(t, db, "PRAGMA ignore_check_constraints = ON")
			exec(t, db, "UPDATE revision_heads SET sequence = ?", sequence)
			ctx := t.Context()
			// A have that converts to the stored sequence must not match it.
			held.Sequence = uint64(sequence)
			for name, err := range map[string]error{
				"active":   third(s.Active(ctx, "a")),
				"load":     third(s.Load(ctx, "a", held)),
				"activate": second(s.Activate(ctx, revisions.Activation{Name: "a", Number: 1, ExpectActive: 1}, accept)),
			} {
				if !errors.Is(err, revisions.ErrCorrupt) {
					t.Errorf("%s: %v", name, err)
				}
			}
		})
	}
}

// Every method reports a database error instead of an empty result.
func TestClosedDatabase(t *testing.T) {
	t.Parallel()
	s, db := newStore(t)
	add(t, s, "a", "v1")
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	for name, err := range map[string]error{
		"append":   second(s.Append(ctx, revisions.Draft{Name: "a"}, 1)),
		"activate": second(s.Activate(ctx, revisions.Activation{Name: "a", Number: 1}, accept)),
		"get":      second(s.Get(ctx, "a", 1)),
		"latest":   second(s.Latest(ctx, "a")),
		"list":     second(s.List(ctx, "a", revisions.ListOptions{})),
		"prune":    second(s.Prune(ctx, "a", 1)),
		"active":   third(s.Active(ctx, "a")),
		"load":     third(s.Load(ctx, "a", revisions.Head{Sequence: 1})),
		"install":  revisions.Install(ctx, db),
		"verify":   revisions.Verify(ctx, db),
	} {
		if err == nil || !strings.HasPrefix(err.Error(), "revisions: ") || strings.Count(err.Error(), "revisions: ") != 1 {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}
