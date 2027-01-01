package live

import (
	"context"
	"testing"
)

// Get must answer while the lock of the Value is held.
func TestGetTakesNoLock(t *testing.T) {
	t.Parallel()

	v, err := New(func(context.Context, uint64) (Snapshot[int], error) {
		return Snapshot[int]{Value: 42, Sequence: 1}, nil
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}

	if _, err := v.GetFresh(t.Context(), 0); err != nil {
		t.Fatalf("GetFresh: %v", err)
	}

	v.mu.Lock()
	defer v.mu.Unlock()

	// A Get that locked would deadlock here.
	got, err := v.Get()
	if err != nil || got.Value != 42 {
		t.Fatalf("Get() = %+v, %v", got, err)
	}
}
