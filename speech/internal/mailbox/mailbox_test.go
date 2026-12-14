package mailbox_test

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/speech/internal/mailbox"
)

func mergeInts(last *int, v int) bool {
	if v < 0 {
		*last = v
		return true
	}
	return false
}

func TestOrderMergeAndClose(t *testing.T) {
	t.Parallel()
	b := mailbox.New[int](4)
	ctx := t.Context()
	for _, v := range []int{1, 2, -3, -4} {
		if !b.Push(ctx, v, mergeInts) {
			t.Fatal("Push failed")
		}
	}
	boom := errors.New("boom")
	b.Close(boom)
	b.Close(nil) // only the first counts
	if b.Push(ctx, 9, nil) {
		t.Error("Push after Close succeeded")
	}
	var got []int
	for {
		v, ok, err := b.Pop(ctx)
		if !ok {
			if !errors.Is(err, boom) {
				t.Errorf("terminal error = %v", err)
			}
			break
		}
		got = append(got, v)
	}
	if len(got) != 2 || got[0] != 1 || got[1] != -4 {
		t.Errorf("got %v, want [1 -4]", got)
	}
	if !b.Closed() {
		t.Error("Closed = false")
	}
}

func TestPushBlocksWhenFull(t *testing.T) {
	t.Parallel()
	b := mailbox.New[int](1)
	ctx := t.Context()
	b.Push(ctx, 1, nil)
	done := make(chan bool, 1)
	go func() { done <- b.Push(ctx, 2, nil) }()
	select {
	case <-done:
		t.Fatal("Push did not block on a full box")
	case <-time.After(20 * time.Millisecond):
	}
	if v, ok, _ := b.Pop(ctx); !ok || v != 1 {
		t.Fatalf("Pop = %d, %v", v, ok)
	}
	if !<-done {
		t.Error("blocked Push failed after space opened")
	}
}

func TestContextEndsWaits(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	b := mailbox.New[int](0) // at least one slot
	if _, ok, err := b.Pop(ctx); ok || !errors.Is(err, context.Canceled) {
		t.Errorf("Pop = %v, %v", ok, err)
	}
	b.Push(t.Context(), 1, nil)
	if b.Push(ctx, 2, nil) {
		t.Error("Push into a full box succeeded with a canceled context")
	}
}
