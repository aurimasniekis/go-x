package auditchain_test

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"
)

func TestSize(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		hours []int // event times, in hours from epoch
		cut   int   // cutoff of a Prune before measuring, 0 for none
		want  int64
	}{
		{name: "empty log"},
		{name: "single event", hours: []int{0}, want: 1},
		{name: "several events", hours: []int{0, 1, 2}, want: 3},
		// The newest event and the audit.pruned one remain.
		{name: "after a prune", hours: []int{0, 1, 2, 3}, cut: 100, want: 2},
		// Two events kept by their time, and the audit.pruned one.
		{name: "after a partial prune", hours: []int{0, 1, 2, 3}, cut: 2, want: 3},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, db := newStore(t)
			appendAt(t, s, db, tt.hours...)
			if tt.cut > 0 {
				if _, err := s.Prune(t.Context(), epoch.Add(time.Duration(tt.cut)*time.Hour)); err != nil {
					t.Fatal(err)
				}
			}
			res := verify(t, s)
			wantBytes := storedBytes(t, db, res.HeadSeq)

			events, bytes, err := s.Size(t.Context())
			if err != nil || events != tt.want || bytes != wantBytes {
				t.Fatalf("Size = %d, %d, %v; want %d, %d", events, bytes, err, tt.want, wantBytes)
			}
			if events != res.Events {
				t.Errorf("Size = %d events, Verify counts %d", events, res.Events)
			}
		})
	}
}

func TestSizeAgainstPrunePreview(t *testing.T) {
	t.Parallel()
	s, db := newStore(t)
	appendAt(t, s, db, 0, 1, 2, 3)

	old, oldBytes, err := s.PrunePreview(t.Context(), epoch.Add(100*time.Hour))
	if err != nil || old != 3 {
		t.Fatalf("PrunePreview = %d, %d, %v; want all but the newest event", old, oldBytes, err)
	}
	newestBytes := storedBytes(t, db, 4) - storedBytes(t, db, 3)
	events, bytes, err := s.Size(t.Context())
	if err != nil || events != old+1 || bytes != oldBytes+newestBytes {
		t.Fatalf("Size = %d, %d, %v; want %d, %d", events, bytes, err, old+1, oldBytes+newestBytes)
	}
}

func TestSizeErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		damage string
	}{
		{"no table", "DROP TABLE audit_events"},
		{"no column", "ALTER TABLE audit_events DROP COLUMN details"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, db := fill(t, 3)
			exec(t, db, tt.damage)
			events, bytes, err := s.Size(t.Context())
			if events != 0 || bytes != 0 || err == nil ||
				!strings.HasPrefix(err.Error(), "auditchain: measure events: ") || errors.Unwrap(err) == nil {
				t.Errorf("Size = %d, %d, %v; want a wrapped error", events, bytes, err)
			}
		})
	}
	t.Run("canceled", func(t *testing.T) {
		t.Parallel()
		s, _ := fill(t, 3)
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if events, bytes, err := s.Size(ctx); events != 0 || bytes != 0 || !errors.Is(err, context.Canceled) {
			t.Errorf("Size = %d, %d, %v; want context.Canceled", events, bytes, err)
		}
	})
}
