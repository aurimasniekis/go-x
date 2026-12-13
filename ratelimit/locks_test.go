package ratelimit_test

import (
	"context"
	"errors"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/ratelimit"
)

func TestLocksMutualExclusion(t *testing.T) {
	t.Parallel()
	var (
		l       ratelimit.Locks
		wg      sync.WaitGroup
		counter int // guarded by the lock for "k"
	)
	for range 100 {
		wg.Go(func() {
			unlock, err := l.Lock(t.Context(), "k")
			if err != nil {
				t.Error(err)
				return
			}
			defer unlock()
			counter++
		})
	}
	wg.Wait()
	if counter != 100 {
		t.Fatalf("counter = %d; want 100", counter)
	}
}

func TestLocksIndependentKeys(t *testing.T) {
	t.Parallel()
	var l ratelimit.Locks
	unlockA, err := l.Lock(t.Context(), "a")
	if err != nil {
		t.Fatal(err)
	}
	defer unlockA()
	unlockB, err := l.Lock(t.Context(), "b")
	if err != nil {
		t.Fatalf("Lock(b) while a is held = %v", err)
	}
	unlockB()
}

func TestLocksCanceled(t *testing.T) {
	t.Parallel()
	var l ratelimit.Locks
	unlock, err := l.Lock(t.Context(), "k")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := l.Lock(ctx, "k"); !errors.Is(err, context.Canceled) {
		t.Fatalf("Lock on a held key with a canceled context = %v; want context.Canceled", err)
	}
	unlock()
	unlock() // a second call has no effect
	unlock2, err := l.Lock(t.Context(), "k")
	if err != nil {
		t.Fatalf("Lock after unlock = %v", err)
	}
	unlock2()
}
