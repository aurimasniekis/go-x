package auditchain_test

import (
	"strings"
	"testing"
)

func TestVerifyEmptyAndIntact(t *testing.T) {
	t.Parallel()
	s, _ := newStore(t)
	if res := verify(t, s); !res.OK || res.Events != 0 || res.HeadSeq != 0 || res.HeadHash != nil {
		t.Fatalf("empty chain = %+v", res)
	}
	for i := range 3 {
		if err := s.Write(t.Context(), event(i)); err != nil {
			t.Fatal(err)
		}
	}
	res := verify(t, s)
	if !res.OK || res.Events != 3 || res.HeadSeq != 3 || len(res.HeadHash) != 32 || res.PrunedThrough != 0 {
		t.Fatalf("intact chain = %+v", res)
	}
}

func TestTamper(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		mutate   string
		wantAt   int64
		wantPart string
	}{
		{"edit action", "UPDATE auditchain_events SET action = 'x.y' WHERE seq = 2", 2, "modified"},
		{"edit actor", "UPDATE auditchain_events SET actor_id = 'mallory' WHERE seq = 3", 3, "modified"},
		{"edit time", "UPDATE auditchain_events SET at = at + 1 WHERE seq = 1", 1, "modified"},
		{"edit details", "UPDATE auditchain_events SET details = '{}' WHERE seq = 4", 4, "modified"},
		{"edit and rehash only the event", "UPDATE auditchain_events SET hash = prev_hash WHERE seq = 2", 2, "modified"},
		{"delete first", "DELETE FROM auditchain_events WHERE seq = 1", 2, "gap"},
		{"delete middle", "DELETE FROM auditchain_events WHERE seq = 3", 4, "gap"},
		{"reorder", "UPDATE auditchain_events SET seq = 100 WHERE seq = 2; UPDATE auditchain_events SET seq = 2 WHERE seq = 3; UPDATE auditchain_events SET seq = 3 WHERE seq = 100", 2, "previous hash"},
		{"renumber", "UPDATE auditchain_events SET seq = seq + 10 WHERE seq >= 3", 13, "gap"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, db := fill(t, 5)
			exec(t, db, tt.mutate)
			res := verify(t, s)
			if res.OK || res.BrokenAt != tt.wantAt || !strings.Contains(res.Problem, tt.wantPart) || res.HeadHash != nil {
				t.Fatalf("Verify = %+v, want broken at %d (%q)", res, tt.wantAt, tt.wantPart)
			}
		})
	}
}
