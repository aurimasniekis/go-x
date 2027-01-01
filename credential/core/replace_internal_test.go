package credential

import (
	"context"
	"testing"

	"github.com/aurimasniekis/go-x/audit"
)

// The records of two Replace calls must be in the order of their swaps, so
// the lock is held from the record to the swap.
func TestReplaceRecordsUnderItsLock(t *testing.T) {
	t.Parallel()
	var b *Broker
	held := false
	rec := audit.New(audit.SinkFunc(func(context.Context, audit.Event) error {
		if b.replace.TryLock() {
			b.replace.Unlock()
		} else {
			held = true
		}
		return nil
	}))
	b, err := New(nil, WithAudit(rec))
	if err != nil {
		t.Fatal(err)
	}
	if err := b.Replace(t.Context(), nil); err != nil {
		t.Fatal(err)
	}
	if !held {
		t.Error("the record is written without the lock")
	}
}
