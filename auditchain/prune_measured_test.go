package auditchain_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/sqlitedb"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

// mixed returns a Store whose prune at epoch+10h removes the first 9 of 12
// events, 4 per transaction. Some of those are newer than the cutoff, and the
// events after the boundary are kept.
func mixed(t *testing.T) (*auditchain.Store, *sqlitedb.DB) {
	t.Helper()
	s, db := newStore(t)
	appendAt(t, s, db, 0, 1, 50, 2, 3, 60, 4, 5, 6, 70, 80, 90)
	auditchain.SetPruneBatch(s, 4)
	return s, db
}

var mixedCutoff = epoch.Add(10 * time.Hour)

// wantRemoved is what removing the events up to seq gives.
func wantRemoved(t *testing.T, db *sqlitedb.DB, seq int64) auditchain.PruneResult {
	t.Helper()
	return auditchain.PruneResult{Events: seq, Bytes: storedBytes(t, db, seq)}
}

func TestPruneMeasured(t *testing.T) {
	t.Parallel()
	s, db := mixed(t)
	want := wantRemoved(t, db, 9)
	events, size, err := s.PrunePreview(t.Context(), mixedCutoff)
	if err != nil || (auditchain.PruneResult{Events: events, Bytes: size}) != want {
		t.Fatalf("PrunePreview = %d, %d, %v; want %+v", events, size, err, want)
	}
	plain, _ := mixed(t)
	n, err := plain.Prune(t.Context(), mixedCutoff)
	if err != nil || n != want.Events {
		t.Fatalf("Prune = %d, %v; want %d", n, err, want.Events)
	}

	got, err := s.PruneMeasured(t.Context(), mixedCutoff, nil)
	if err != nil || got != want {
		t.Fatalf("PruneMeasured = %+v, %v; want %+v", got, err, want)
	}
	if res := verify(t, s); !res.OK || res.PrunedThrough != 9 {
		t.Errorf("Verify = %+v", res)
	}

	// Nothing is older than epoch.
	got, err = s.PruneMeasured(t.Context(), epoch, nil)
	if err != nil || got != (auditchain.PruneResult{}) {
		t.Errorf("PruneMeasured with nothing due = %+v, %v; want zero", got, err)
	}
}

func TestPruneMeasuredStops(t *testing.T) {
	t.Parallel()
	// Each of these lets the first batch commit and stops the second.
	tests := []struct {
		name  string
		setup func(t *testing.T, db *sqlitedb.DB, cancel context.CancelFunc) (check pruneCheck)
		want  func(err error) bool
	}{
		{
			"check error",
			func(*testing.T, *sqlitedb.DB, context.CancelFunc) pruneCheck {
				calls := 0
				return func(context.Context, *sqlitedb.Tx) error {
					if calls++; calls == 2 {
						return errStop
					}
					return nil
				}
			},
			func(err error) bool { return errors.Is(err, errStop) },
		},
		{
			"canceled context",
			func(_ *testing.T, _ *sqlitedb.DB, cancel context.CancelFunc) pruneCheck {
				return func(_ context.Context, tx *sqlitedb.Tx) error {
					tx.AfterCommit(cancel)
					return nil
				}
			},
			func(err error) bool { return errors.Is(err, context.Canceled) },
		},
		{
			// The DELETE fails, after the batch was measured.
			"failing batch",
			func(t *testing.T, db *sqlitedb.DB, _ context.CancelFunc) pruneCheck {
				t.Helper()
				exec(t, db, "CREATE TRIGGER keep BEFORE DELETE ON audit_events WHEN OLD.seq = 6 BEGIN SELECT RAISE(ABORT, 'keep'); END")
				return nil
			},
			func(err error) bool { return err != nil },
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, db := mixed(t)
			want := wantRemoved(t, db, 4)
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			got, err := s.PruneMeasured(ctx, mixedCutoff, tt.setup(t, db, cancel))
			if !tt.want(err) || got != want {
				t.Fatalf("PruneMeasured = %+v, %v; want %+v and an error", got, err, want)
			}
			if res := verify(t, s); !res.OK || res.PrunedThrough != want.Events {
				t.Errorf("Verify = %+v, want pruned through %d", res, want.Events)
			}
		})
	}
}

// A second call runs between the first and second batch of the first one.
func TestPruneMeasuredOverlapping(t *testing.T) {
	t.Parallel()
	s, db := mixed(t)
	want := wantRemoved(t, db, 9)
	var inner auditchain.PruneResult
	calls := 0
	outer, err := s.PruneMeasured(t.Context(), mixedCutoff, func(ctx context.Context, tx *sqlitedb.Tx) error {
		if calls++; calls == 1 {
			tx.AfterCommit(func() {
				var err error
				if inner, err = s.PruneMeasured(ctx, mixedCutoff, nil); err != nil {
					t.Error(err)
				}
			})
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	sum := auditchain.PruneResult{Events: outer.Events + inner.Events, Bytes: outer.Bytes + inner.Bytes}
	if outer.Events != 4 || inner.Events != 5 || sum != want {
		t.Errorf("outer %+v + inner %+v, want 4 and 5 events adding up to %+v", outer, inner, want)
	}
	if res := verify(t, s); !res.OK || res.PrunedThrough != 9 {
		t.Errorf("Verify = %+v", res)
	}
}

func TestPruneMeasuredBusy(t *testing.T) {
	t.Parallel()
	s, arm, retries := busyStore(t, 3)
	events, size, err := s.PrunePreview(t.Context(), epoch.Add(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	arm("auditchain.prune")
	got, err := s.PruneMeasured(t.Context(), epoch.Add(24*time.Hour), nil)
	if want := (auditchain.PruneResult{Events: events, Bytes: size}); err != nil || got != want {
		t.Fatalf("PruneMeasured = %+v, %v; want %+v", got, err, want)
	}
	if n := retries.Load(); n != 1 {
		t.Errorf("retries = %d, want 1", n)
	}
}

func TestPruneMeasuredCommitFails(t *testing.T) {
	t.Parallel()
	errCommit := errors.New("commit failed")
	db := sqlitetest.Open(t, sqlitetest.CommitFault(func(name string) error {
		if name == "auditchain.prune" {
			return errCommit
		}
		return nil
	}))
	s, err := auditchain.New(t.Context(), db)
	if err != nil {
		t.Fatal(err)
	}
	appendAt(t, s, db, 0, 1)
	got, err := s.PruneMeasured(t.Context(), mixedCutoff, nil)
	if !errors.Is(err, errCommit) || got != (auditchain.PruneResult{}) {
		t.Fatalf("PruneMeasured = %+v, %v; want zero and the commit error", got, err)
	}
}

// A database error at any step of a batch removes and reports nothing.
func TestPruneMeasuredDatabaseErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		query string
	}{
		{"head", "DROP TABLE audit_events"},
		{"anchor", "DROP TABLE audit_prune"},
		{"measure", "ALTER TABLE audit_events DROP COLUMN details"},
		{"record anchor", "CREATE TRIGGER fail BEFORE INSERT ON audit_prune BEGIN SELECT RAISE(ABORT, 'fail'); END"},
		{"record event", "CREATE TRIGGER fail BEFORE INSERT ON audit_events BEGIN SELECT RAISE(ABORT, 'fail'); END"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, db := mixed(t)
			exec(t, db, tt.query)
			got, err := s.PruneMeasured(t.Context(), mixedCutoff, nil)
			if err == nil || got != (auditchain.PruneResult{}) {
				t.Errorf("PruneMeasured = %+v, %v; want zero and an error", got, err)
			}
		})
	}
}
