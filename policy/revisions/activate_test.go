package revisions_test

import (
	"context"
	"database/sql"
	"errors"
	"math"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/aurimasniekis/go-x/policy/revisions"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

func TestInvalidDocumentNeverActive(t *testing.T) {
	t.Parallel()
	for _, before := range []int64{0, 1} {
		s, db := newStore(t)
		ctx := t.Context()
		add(t, s, "a", "good")
		add(t, s, "a", "bad")
		var sequence uint64
		if before > 0 {
			sequence = activate(t, s, "a", before, 0).Sequence
		}
		a := revisions.Activation{Name: "a", Number: 2, ExpectActive: before}
		validate := func(_ context.Context, name string, content []byte) error {
			if name != "a" || string(content) != "bad" {
				t.Errorf("validator got %q %q", name, content)
			}
			return errBad
		}
		_, err := s.Activate(ctx, a, validate)
		if !errors.Is(err, revisions.ErrInvalidDocument) || !errors.Is(err, errBad) {
			t.Fatalf("Activate: %v", err)
		}
		err = db.Tx(ctx, "test", func(tx *sqlitedb.Tx) error {
			_, err := s.ActivateTx(ctx, tx, a, validate)
			return err
		})
		if !errors.Is(err, revisions.ErrInvalidDocument) {
			t.Fatalf("ActivateTx: %v", err)
		}
		func() {
			defer func() {
				if recover() == nil {
					t.Error("no panic")
				}
			}()
			_, _ = s.Activate(ctx, a, func(context.Context, string, []byte) error { panic("boom") })
		}()
		wantActive(t, s, "a", before, sequence)
	}
}

func TestContextEndsDuringValidation(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	add(t, s, "a", "v1")
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, err := s.Activate(ctx, revisions.Activation{Name: "a", Number: 1}, func(context.Context, string, []byte) error {
		cancel()
		return nil
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	wantActive(t, s, "a", 0, 0)
}

func TestRollbackGrowsSequence(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	add(t, s, "a", "v1")
	add(t, s, "a", "v2")
	var expect int64
	for i, number := range []int64{1, 2, 1, 1} {
		h := activate(t, s, "a", number, expect)
		want := revisions.Head{Name: "a", Number: number, Sequence: uint64(i + 1), ActivatedAt: epoch}
		if h != want {
			t.Fatalf("head = %+v, want %+v", h, want)
		}
		_, got, err := s.Active(t.Context(), "a")
		if err != nil || got.Sequence != want.Sequence || !got.ActivatedAt.Equal(epoch) {
			t.Fatalf("Active head = %+v, %v", got, err)
		}
		expect = number
	}
	// Sequences are per name.
	add(t, s, "b", "v1")
	if h := activate(t, s, "b", 1, 0); h.Sequence != 1 {
		t.Errorf("sequence of b = %d", h.Sequence)
	}
}

func TestMinSequence(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	add(t, s, "a", "v1")
	activate(t, s, "a", 1, 0)
	for _, c := range []struct{ min, want uint64 }{{100, 100}, {5, 101}, {math.MaxInt64, math.MaxInt64}} {
		h, err := s.Activate(t.Context(), revisions.Activation{Name: "a", Number: 1, ExpectActive: 1, MinSequence: c.min}, accept)
		if err != nil || h.Sequence != c.want {
			t.Fatalf("min %d: sequence = %d, %v; want %d", c.min, h.Sequence, err, c.want)
		}
	}
	// The sequence cannot wrap around.
	_, err := s.Activate(t.Context(), revisions.Activation{Name: "a", Number: 1, ExpectActive: 1}, accept)
	if !errors.Is(err, revisions.ErrCorrupt) {
		t.Fatalf("at the maximum: %v", err)
	}
	wantActive(t, s, "a", 1, math.MaxInt64)
}

func TestActivateConflict(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	add(t, s, "a", "v1")
	add(t, s, "a", "v2")
	add(t, s, "a", "v3")
	activate(t, s, "a", 2, 0)
	for _, expect := range []int64{0, 1, 3} {
		_, err := s.Activate(t.Context(), revisions.Activation{Name: "a", Number: 3, ExpectActive: expect}, accept)
		if !errors.Is(err, revisions.ErrConflict) {
			t.Errorf("expect %d: %v", expect, err)
		}
	}
	_, err := s.Activate(t.Context(), revisions.Activation{Name: "a", Number: 4, ExpectActive: 2}, accept)
	if !errors.Is(err, revisions.ErrNotFound) {
		t.Errorf("missing revision: %v", err)
	}
	wantActive(t, s, "a", 2, 1)
}

// The checks are made again after validation, which runs without a lock.
func TestChangeDuringValidation(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		change func(t *testing.T, s *revisions.Store, db *sqlitedb.DB)
		want   error
		active int64
		seq    uint64
	}{
		{"another activation", func(t *testing.T, s *revisions.Store, _ *sqlitedb.DB) {
			t.Helper()
			activate(t, s, "a", 3, 0)
		}, revisions.ErrConflict, 3, 1},
		{"pruned", func(t *testing.T, s *revisions.Store, _ *sqlitedb.DB) {
			t.Helper()
			if _, err := s.Prune(t.Context(), "a", 1); err != nil {
				t.Fatal(err)
			}
		}, revisions.ErrNotFound, 0, 0},
		{"rewritten", func(t *testing.T, _ *revisions.Store, db *sqlitedb.DB) {
			t.Helper()
			exec(t, db, "UPDATE revisions SET digest = 'sha256:00' WHERE number = 1")
		}, revisions.ErrCorrupt, 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			s, db := newStore(t)
			for _, v := range []string{"v1", "v2", "v3"} {
				add(t, s, "a", v)
			}
			_, err := s.Activate(t.Context(), revisions.Activation{Name: "a", Number: 1}, func(context.Context, string, []byte) error {
				c.change(t, s, db)
				return nil
			})
			if !errors.Is(err, c.want) {
				t.Fatalf("err = %v, want %v", err, c.want)
			}
			wantActive(t, s, "a", c.active, c.seq)
		})
	}
}

// racingQ runs race just before the first UPDATE, as another writer could when
// the transaction does not hold the write lock from its start.
type racingQ struct {
	revisions.Querier
	race string
}

func (r racingQ) ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error) {
	if strings.HasPrefix(query, "UPDATE") {
		if _, err := r.Querier.ExecContext(ctx, r.race); err != nil {
			return nil, err
		}
	}
	return r.Querier.ExecContext(ctx, query, args...)
}

func TestSwapComparesSequence(t *testing.T) {
	t.Parallel()
	s, db := newStore(t)
	add(t, s, "a", "v1")
	activate(t, s, "a", 1, 0)
	ctx := t.Context()
	err := db.Tx(ctx, "test", func(tx *sqlitedb.Tx) error {
		_, err := s.ActivateTx(ctx, racingQ{Querier: tx, race: "UPDATE revision_heads SET sequence = 9"},
			revisions.Activation{Name: "a", Number: 1, ExpectActive: 1}, accept)
		return err
	})
	if !errors.Is(err, revisions.ErrConflict) {
		t.Fatalf("err = %v", err)
	}
	wantActive(t, s, "a", 1, 1)
}

func TestActivateSeveralNames(t *testing.T) {
	t.Parallel()
	s, db := newStore(t)
	ctx := t.Context()
	names := []string{"rules", "limits"}
	for _, n := range names {
		add(t, s, n, "old")
		add(t, s, n, "new")
		activate(t, s, n, 1, 0)
	}
	both := func(second revisions.Validator) error {
		return db.Tx(ctx, "test", func(tx *sqlitedb.Tx) error {
			for i, v := range []revisions.Validator{accept, second} {
				a := revisions.Activation{Name: names[i], Number: 2, ExpectActive: 1}
				if _, err := s.ActivateTx(ctx, tx, a, v); err != nil {
					return err
				}
			}
			return nil
		})
	}
	if err := both(reject); !errors.Is(err, revisions.ErrInvalidDocument) {
		t.Fatal(err)
	}
	for _, n := range names {
		wantActive(t, s, n, 1, 1)
	}
	if err := both(accept); err != nil {
		t.Fatal(err)
	}
	for _, n := range names {
		wantActive(t, s, n, 2, 2)
	}
}

// A busy commit is retried: the sequence grows once, and a failed commit
// activates nothing.
func TestCommitFaults(t *testing.T) {
	t.Parallel()
	var busy, broken atomic.Bool
	boom := errors.New("boom")
	s, _ := newStore(t, sqlitetest.CommitFault(func(string) error {
		if busy.CompareAndSwap(true, false) {
			return sqlitetest.Busy()
		}
		if broken.Load() {
			return boom
		}
		return nil
	}))
	add(t, s, "a", "v1")
	busy.Store(true)
	validations := 0
	h, err := s.Activate(t.Context(), revisions.Activation{Name: "a", Number: 1}, func(context.Context, string, []byte) error {
		validations++
		return nil
	})
	if err != nil || h.Sequence != 1 || validations != 1 {
		t.Fatalf("head %+v, %v, %d validations", h, err, validations)
	}
	broken.Store(true)
	ctx := t.Context()
	for name, err := range map[string]error{
		"activate": second(s.Activate(ctx, revisions.Activation{Name: "a", Number: 1, ExpectActive: 1}, accept)),
		"append":   second(s.Append(ctx, revisions.Draft{Name: "a"}, 1)),
		"prune":    second(s.Prune(ctx, "a", 1)),
	} {
		if !errors.Is(err, boom) || !strings.HasPrefix(err.Error(), "revisions: "+name+": ") {
			t.Errorf("%s: %v", name, err)
		}
	}
	broken.Store(false)
	wantActive(t, s, "a", 1, 1)
	if n, err := s.Latest(ctx, "a"); n != 1 || err != nil {
		t.Errorf("Latest = %d, %v", n, err)
	}
}

func TestLoad(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	ctx := t.Context()
	for _, have := range []uint64{0, 1} {
		if _, _, err := s.Load(ctx, "a", have); !errors.Is(err, revisions.ErrNotActive) {
			t.Fatalf("unknown name, have %d: %v", have, err)
		}
	}
	add(t, s, "a", "v1")
	if _, _, err := s.Load(ctx, "a", 1); !errors.Is(err, revisions.ErrNotActive) {
		t.Fatalf("draft only: %v", err)
	}
	activate(t, s, "a", 1, 0)
	activate(t, s, "a", 1, 1)
	for _, have := range []uint64{0, 1, 3, math.MaxUint64} {
		r, h, err := s.Load(ctx, "a", have)
		if err != nil || string(r.Content) != "v1" || h.Sequence != 2 {
			t.Fatalf("have %d: %q, %+v, %v", have, r.Content, h, err)
		}
	}
	r, h, err := s.Load(ctx, "a", 2)
	if !errors.Is(err, revisions.ErrUnchanged) || r.Content != nil || h != (revisions.Head{}) {
		t.Fatalf("unchanged: %q, %+v, %v", r.Content, h, err)
	}
}

// Load does not read the content when nothing changed.
func TestLoadUnchangedReadsNoContent(t *testing.T) {
	t.Parallel()
	s, db := newStore(t)
	add(t, s, "a", "v1")
	activate(t, s, "a", 1, 0)
	exec(t, db, "DROP TABLE revisions")
	if _, _, err := s.Load(t.Context(), "a", 1); !errors.Is(err, revisions.ErrUnchanged) {
		t.Fatal(err)
	}
}
