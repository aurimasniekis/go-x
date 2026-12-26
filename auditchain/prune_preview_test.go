package auditchain_test

import (
	"context"
	"database/sql"
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/sqlitedb"
)

// appendAt appends one event per offset, in hours from epoch.
func appendAt(t *testing.T, s *auditchain.Store, db *sqlitedb.DB, hours ...int) {
	t.Helper()
	err := db.Tx(t.Context(), "test", func(tx *sqlitedb.Tx) error {
		for _, h := range hours {
			// The multi-byte name makes bytes differ from characters.
			e := audit.Event{
				Action: "bulk.add", Time: epoch.Add(time.Duration(h) * time.Hour),
				Actor: audit.Actor{Kind: audit.KindUser, Name: "Žemė"},
			}
			if _, err := s.Append(t.Context(), tx, e); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}

// storedBytes sums the lengths of the values of the events up to seq.
func storedBytes(t *testing.T, db *sqlitedb.DB, seq int64) int64 {
	t.Helper()
	rows, err := db.Read().QueryContext(t.Context(), "SELECT * FROM audit_events WHERE seq <= ?", seq)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close() //nolint:errcheck // read-only cursor
	cols, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	var total int64
	for rows.Next() {
		vals := make([]sql.RawBytes, len(cols))
		dest := make([]any, len(cols))
		for i := range vals {
			dest[i] = &vals[i]
		}
		if err := rows.Scan(dest...); err != nil {
			t.Fatal(err)
		}
		for _, v := range vals {
			total += int64(len(v))
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return total
}

// dump returns a fingerprint of both tables.
func dump(t *testing.T, db *sqlitedb.DB) string {
	t.Helper()
	var out string
	err := db.Read().QueryRowContext(t.Context(), `SELECT
		(SELECT COUNT(*) || ':' || COALESCE(group_concat(seq || '=' || hex(hash)), '') FROM audit_events) ||
		(SELECT '/' || COUNT(*) || ':' || COALESCE(group_concat(through_seq || '=' || pruned), '') FROM audit_prune)`).Scan(&out)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestPrunePreview(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		hours []int // event times, in hours from epoch
		batch int64 // events per Prune transaction, 0 for the default
		first int   // cutoff of an earlier Prune, 0 for none
		cut   int   // cutoff, in hours from epoch
		want  int64
	}{
		{name: "empty chain", cut: 100},
		{name: "nothing old enough", hours: []int{1, 2, 3}, cut: 1},
		{name: "only the head is old", hours: []int{50, 50, 0}, cut: 10},
		{name: "single event", hours: []int{0}, cut: 10},
		{name: "head stays", hours: []int{0, 1, 2}, cut: 100, want: 2},
		{name: "out-of-order times", hours: []int{0, 50, 0, 50, 60}, cut: 10, want: 3},
		{name: "more than one batch", hours: []int{0, 0, 50, 50, 0, 0, 0, 0, 0, 0, 0, 60}, batch: 4, cut: 10, want: 11},
		{name: "already pruned", hours: []int{0, 1, 2, 3}, first: 2, cut: 2},
		{name: "partly pruned", hours: []int{0, 1, 2, 3, 4, 5}, first: 2, cut: 4, want: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, db := newStore(t)
			if tt.batch > 0 {
				auditchain.SetPruneBatch(s, tt.batch)
			}
			appendAt(t, s, db, tt.hours...)
			if tt.first > 0 {
				if _, err := s.Prune(t.Context(), epoch.Add(time.Duration(tt.first)*time.Hour)); err != nil {
					t.Fatal(err)
				}
			}
			cutoff := epoch.Add(time.Duration(tt.cut) * time.Hour)
			through := verify(t, s).PrunedThrough
			var wantBytes int64
			if tt.want > 0 {
				wantBytes = storedBytes(t, db, through+tt.want)
			}

			before := dump(t, db)
			events, bytes, err := s.PrunePreview(t.Context(), cutoff)
			if err != nil || events != tt.want || bytes != wantBytes {
				t.Fatalf("PrunePreview = %d, %d, %v; want %d, %d", events, bytes, err, tt.want, wantBytes)
			}
			if after := dump(t, db); after != before {
				t.Errorf("PrunePreview wrote:\n%s\nwas:\n%s", after, before)
			}

			head := verify(t, s).HeadSeq
			n, err := s.Prune(t.Context(), cutoff)
			if err != nil || n != events {
				t.Fatalf("Prune = %d, %v; preview said %d", n, err, events)
			}
			res := verify(t, s)
			if !res.OK || res.PrunedThrough != through+n || (head > 0 && res.PrunedThrough >= head) {
				t.Errorf("Verify = %+v, head before Prune was %d", res, head)
			}
		})
	}
}

func TestPrunePreviewErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		damage []string
	}{
		{"head", []string{"DROP TABLE audit_events"}},
		{"anchor", []string{"DROP TABLE audit_prune"}},
		{"boundary", []string{"DROP INDEX audit_events_at", "ALTER TABLE audit_events DROP COLUMN at"}},
		{"measure", []string{"ALTER TABLE audit_events DROP COLUMN details"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, db := fill(t, 3)
			for _, q := range tt.damage {
				exec(t, db, q)
			}
			events, bytes, err := s.PrunePreview(t.Context(), epoch.Add(24*time.Hour))
			if err == nil || events != 0 || bytes != 0 {
				t.Errorf("PrunePreview = %d, %d, %v; want an error", events, bytes, err)
			}
		})
	}
	t.Run("canceled", func(t *testing.T) {
		t.Parallel()
		s, _ := fill(t, 3)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, _, err := s.PrunePreview(ctx, epoch); !errors.Is(err, context.Canceled) {
			t.Errorf("PrunePreview = %v, want context.Canceled", err)
		}
	})
}
