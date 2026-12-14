package changefeed_test

import (
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/changefeed"
	"github.com/aurimasniekis/go-x/pubsub"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

func TestRecordValidation(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		c       changefeed.Change
		invalid bool
	}{
		{"valid", changefeed.Change{Type: "t", ID: "1", Action: "a"}, false},
		{"full", changefeed.Change{Scope: "s", Type: "t", ID: "1", Action: "a", Version: 3}, false},
		{"no type", changefeed.Change{ID: "1", Action: "a"}, true},
		{"no id", changefeed.Change{Type: "t", Action: "a"}, true},
		{"no action", changefeed.Change{Type: "t", ID: "1"}, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			err := e.db.Tx(t.Context(), "r", func(tx *sqlitedb.Tx) error {
				_, err := e.rec.Record(t.Context(), tx, tt.c)
				return err
			})
			if got := errors.Is(err, changefeed.ErrInvalid); got != tt.invalid {
				t.Fatalf("ErrInvalid = %v, err = %v", got, err)
			}
			if !tt.invalid && err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestRecordAssignsSeqAndTime(t *testing.T) {
	t.Parallel()
	at := time.Date(2026, 1, 2, 3, 4, 5, 6000, time.UTC)
	e := newEnv(t, changefeed.WithClock(func() time.Time { return at }), changefeed.WithClock(nil), nil)
	e.record(t, ch("a"), changefeed.Change{Seq: 99, At: 1, Scope: "s", Type: "doc", ID: "b", Action: changefeed.Updated, Version: 2})
	got, err := changefeed.Since(t.Context(), e.db.Read(), 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	want := []changefeed.Change{
		{Seq: 1, At: at.UnixMicro(), Type: "doc", ID: "a", Action: "created"},
		{Seq: 2, At: at.UnixMicro(), Scope: "s", Type: "doc", ID: "b", Action: "updated", Version: 2},
	}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("got %+v, want %+v", got, want)
	}
}

func TestReadAndPrune(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	e := newEnv(t)
	r := e.db.Read()
	if o, _ := changefeed.Oldest(ctx, r); o != 0 {
		t.Fatalf("empty oldest = %d", o)
	}
	if l, _ := changefeed.Latest(ctx, r); l != 0 {
		t.Fatalf("empty latest = %d", l)
	}
	e.record(t, ch("1"), ch("2"), ch("3"), ch("4"))

	tests := []struct {
		name        string
		after       int64
		limit       int
		wantSeqs    []int64
		wantInvalid bool
	}{
		{"all", 0, 10, []int64{1, 2, 3, 4}, false},
		{"limited", 0, 2, []int64{1, 2}, false},
		{"after", 2, 10, []int64{3, 4}, false},
		{"after newest", 4, 10, nil, false},
		{"zero limit", 0, 0, nil, true},
	}
	for _, tt := range tests {
		got, err := changefeed.Since(ctx, r, tt.after, tt.limit)
		if errors.Is(err, changefeed.ErrInvalid) != tt.wantInvalid {
			t.Fatalf("%s: err = %v", tt.name, err)
		}
		var seqs []int64
		for _, c := range got {
			seqs = append(seqs, c.Seq)
		}
		if len(seqs) != len(tt.wantSeqs) {
			t.Fatalf("%s: got %v, want %v", tt.name, seqs, tt.wantSeqs)
		}
	}

	n, err := changefeed.Prune(ctx, e.db.Write(), 3)
	if err != nil || n != 2 {
		t.Fatalf("Prune = %d, %v", n, err)
	}
	if o, _ := changefeed.Oldest(ctx, r); o != 3 {
		t.Fatalf("oldest = %d", o)
	}
	// Sequence numbers are never reused after pruning everything.
	if _, err := changefeed.Prune(ctx, e.db.Write(), 100); err != nil {
		t.Fatal(err)
	}
	e.record(t, ch("5"))
	if o, _ := changefeed.Oldest(ctx, r); o != 5 {
		t.Fatalf("seq reused: oldest = %d", o)
	}
}

func TestPublishOnlyAfterCommit(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	sub := e.bus.Subscribe(8, changefeed.Topic)
	defer sub.Close()
	boom := errors.New("boom")

	err := e.db.Tx(t.Context(), "rollback", func(tx *sqlitedb.Tx) error {
		if _, err := e.rec.Record(t.Context(), tx, ch("lost")); err != nil {
			return err
		}
		select {
		case c := <-sub.C():
			t.Errorf("published before commit: %+v", c)
		default:
		}
		return boom
	})
	if !errors.Is(err, boom) {
		t.Fatalf("err = %v", err)
	}
	select {
	case c := <-sub.C():
		t.Fatalf("published after rollback: %+v", c)
	default:
	}
	if n, _ := changefeed.Latest(t.Context(), e.db.Read()); n != 0 {
		t.Fatalf("rolled back row visible: latest = %d", n)
	}

	e.record(t, ch("kept"))
	select {
	case c := <-sub.C():
		if c.ID != "kept" || c.Seq != 1 || c.At == 0 {
			t.Fatalf("published %+v", c)
		}
	default:
		t.Fatal("nothing published after commit")
	}
}

func TestNilBusRecords(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	rec := changefeed.NewRecorder(nil)
	err := e.db.Tx(t.Context(), "r", func(tx *sqlitedb.Tx) error {
		_, err := rec.Record(t.Context(), tx, ch("x"))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

func TestDatabaseErrors(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	// No table: every operation fails with a wrapped database error.
	db := openBare(t)
	r := db.Read()
	if _, err := changefeed.Since(ctx, r, 0, 1); err == nil {
		t.Error("Since: nil error")
	}
	if _, err := changefeed.Oldest(ctx, r); err == nil {
		t.Error("Oldest: nil error")
	}
	if _, err := changefeed.Latest(ctx, r); err == nil {
		t.Error("Latest: nil error")
	}
	if _, err := changefeed.Prune(ctx, db.Write(), 1); err == nil {
		t.Error("Prune: nil error")
	}
	err := db.Tx(ctx, "r", func(tx *sqlitedb.Tx) error {
		_, err := changefeed.NewRecorder(pubsub.New[changefeed.Change]()).Record(ctx, tx, ch("x"))
		return err
	})
	if err == nil {
		t.Error("Record: nil error")
	}
}

func BenchmarkRecord(b *testing.B) {
	db := openBare(b)
	ctx := b.Context()
	if err := changefeed.Install(ctx, db.Write()); err != nil {
		b.Fatal(err)
	}
	rec := changefeed.NewRecorder(nil)
	for b.Loop() {
		err := db.Tx(ctx, "r", func(tx *sqlitedb.Tx) error {
			_, err := rec.Record(ctx, tx, ch("x"))
			return err
		})
		if err != nil {
			b.Fatal(err)
		}
	}
}
