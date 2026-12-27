package auditchain_test

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// stopError is a check's own error type.
type stopError struct{ call int }

func (*stopError) Error() string { return "stop" }

var errStop = errors.New("stop here")

type pruneCheck = func(ctx context.Context, tx *sqlitedb.Tx) error

func countEvents(ctx context.Context, t *testing.T, tx *sqlitedb.Tx) int {
	t.Helper()
	var n int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM audit_events").Scan(&n); err != nil {
		t.Error(err)
	}
	return n
}

// batched returns a Store over 11 events that prunes 4 per transaction.
func batched(t *testing.T) (*auditchain.Store, *sqlitedb.DB) {
	t.Helper()
	s, db := fill(t, 11)
	auditchain.SetPruneBatch(s, 4)
	return s, db
}

func TestPruneCheckedCalls(t *testing.T) {
	t.Parallel()
	s, db := batched(t)
	exec(t, db, "CREATE TABLE calls (n INTEGER)")
	var seen, committed []int
	n, err := s.PruneChecked(t.Context(), epoch.Add(24*time.Hour), func(ctx context.Context, tx *sqlitedb.Tx) error {
		seen = append(seen, countEvents(ctx, t, tx))
		// The hook runs only if this transaction commits, and then sees what
		// its batch left behind.
		tx.AfterCommit(func() {
			var left int
			if err := db.Read().QueryRowContext(ctx, "SELECT count(*) FROM audit_events").Scan(&left); err != nil {
				t.Error(err)
			}
			committed = append(committed, left)
		})
		_, err := tx.ExecContext(ctx, "INSERT INTO calls VALUES (1)")
		return err
	})
	if err != nil || n != 10 {
		t.Fatalf("PruneChecked = %d, %v; want 10", n, err)
	}
	// Three batches and the last transaction; each batch adds one event.
	if want := []int{11, 8, 5, 4}; !slices.Equal(seen, want) {
		t.Errorf("events at each call = %v, want %v", seen, want)
	}
	if want := []int{8, 5, 4, 4}; !slices.Equal(committed, want) {
		t.Errorf("events after each commit = %v, want %v", committed, want)
	}
	if res := verify(t, s); !res.OK || res.PrunedThrough != 10 {
		t.Errorf("Verify = %+v", res)
	}
}

// The check appends here, against its contract, only to show that the chain
// head is read after it: the appended event is then the one that is kept.
func TestPruneCheckedRunsBeforeTheFirstRead(t *testing.T) {
	t.Parallel()
	s, _ := fill(t, 3)
	calls := 0
	n, err := s.PruneChecked(t.Context(), epoch.Add(24*time.Hour), func(ctx context.Context, tx *sqlitedb.Tx) error {
		if calls++; calls > 1 {
			return nil
		}
		_, err := s.Append(ctx, tx, audit.Event{Action: "thing.change", Time: epoch.Add(48 * time.Hour)})
		return err
	})
	if err != nil || n != 3 {
		t.Fatalf("PruneChecked = %d, %v; want 3", n, err)
	}
}

func TestPruneCheckedStops(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name        string
		failAt      int // the call that returns an error
		wantDeleted int64
		wantThrough int64
	}{
		{"first batch", 1, 0, 0},
		{"second batch", 2, 4, 4},
		{"third batch", 3, 8, 8},
		{"last transaction, nothing left", 4, 10, 10},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, db := batched(t)
			exec(t, db, "CREATE TABLE calls (n INTEGER)")
			calls := 0
			n, err := s.PruneChecked(t.Context(), epoch.Add(24*time.Hour), func(ctx context.Context, tx *sqlitedb.Tx) error {
				calls++
				if _, err := tx.ExecContext(ctx, "INSERT INTO calls VALUES (?)", calls); err != nil {
					return err
				}
				if calls == tt.failAt {
					return errors.Join(errStop, &stopError{calls})
				}
				return nil
			})
			var typed *stopError
			if !errors.Is(err, errStop) || !errors.As(err, &typed) || typed.call != tt.failAt {
				t.Fatalf("PruneChecked error = %v, want the check's", err)
			}
			if n != tt.wantDeleted || calls != tt.failAt {
				t.Errorf("deleted %d in %d calls, want %d in %d", n, calls, tt.wantDeleted, tt.failAt)
			}
			var kept int
			if err := db.Read().QueryRowContext(t.Context(), "SELECT count(*) FROM calls").Scan(&kept); err != nil {
				t.Fatal(err)
			}
			if kept != tt.failAt-1 {
				t.Errorf("committed check writes = %d, want %d: the failed transaction rolls back", kept, tt.failAt-1)
			}
			if res := verify(t, s); !res.OK || res.PrunedThrough != tt.wantThrough {
				t.Errorf("Verify = %+v, want pruned through %d", res, tt.wantThrough)
			}
		})
	}
}

func TestPruneCheckedNil(t *testing.T) {
	t.Parallel()
	s, _ := batched(t)
	var check pruneCheck
	n, err := s.PruneChecked(t.Context(), epoch.Add(24*time.Hour), check)
	if err != nil || n != 10 {
		t.Fatalf("PruneChecked = %d, %v; want 10", n, err)
	}
	if res := verify(t, s); !res.OK || res.PrunedThrough != 10 {
		t.Fatalf("Verify = %+v", res)
	}
}

func TestPruneCheckedRunsAgainOnBusy(t *testing.T) {
	t.Parallel()
	s, arm, _ := busyStore(t, 3)
	arm("auditchain.prune")
	calls := 0
	n, err := s.PruneChecked(t.Context(), epoch.Add(24*time.Hour), func(context.Context, *sqlitedb.Tx) error {
		calls++
		return nil
	})
	// The first batch twice, then the last transaction.
	if err != nil || n != 2 || calls != 3 {
		t.Fatalf("PruneChecked = %d, %v after %d calls; want 2 after 3", n, err, calls)
	}
}
