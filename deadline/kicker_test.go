package deadline_test

import (
	"slices"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/deadline"
)

func pending(k *deadline.Kicker) bool {
	select {
	case <-k.C():
		return true
	default:
		return false
	}
}

func TestKickerCoalesces(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name  string
		kicks int
		want  bool
	}{
		{name: "no kick", kicks: 0, want: false},
		{name: "one kick", kicks: 1, want: true},
		{name: "many kicks collapse", kicks: 100, want: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()

			var k deadline.Kicker
			for range tt.kicks {
				k.Kick()
			}

			if got := pending(&k); got != tt.want {
				t.Fatalf("first receive = %v, want %v", got, tt.want)
			}

			if pending(&k) {
				t.Fatal("second receive found another wake-up")
			}
		})
	}
}

func TestKickerKeys(t *testing.T) {
	t.Parallel()

	var k deadline.Kicker

	if got := k.Take(); got != nil {
		t.Fatalf("Take on a fresh kicker = %v, want nil", got)
	}

	k.Kick("b", "a")
	k.Kick("b")
	k.Kick()

	if !pending(&k) {
		t.Fatal("no wake-up after keyed kicks")
	}

	if got, want := k.Take(), []string{"a", "b"}; !slices.Equal(got, want) {
		t.Fatalf("Take = %v, want %v", got, want)
	}

	if got := k.Take(); got != nil {
		t.Fatalf("second Take = %v, want nil", got)
	}

	k.Kick("c")

	if got, want := k.Take(), []string{"c"}; !slices.Equal(got, want) {
		t.Fatalf("Take after reuse = %v, want %v", got, want)
	}
}

func TestKickerTakeLeavesWakeUp(t *testing.T) {
	t.Parallel()

	var k deadline.Kicker
	k.Kick("a")
	_ = k.Take()

	if !pending(&k) {
		t.Fatal("Take consumed the pending wake-up")
	}
}

func TestKickerConcurrent(t *testing.T) {
	t.Parallel()

	var (
		k  deadline.Kicker
		wg sync.WaitGroup
	)

	for _, key := range []string{"a", "b", "c", "d"} {
		wg.Go(func() {
			for range 100 {
				k.Kick(key)
				_ = k.Take()
			}

			k.Kick(key)
		})
	}

	wg.Wait()

	if got := k.Take(); len(got) > 4 {
		t.Fatalf("Take = %v, more keys than were used", got)
	}
}
