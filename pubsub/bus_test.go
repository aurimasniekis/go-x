package pubsub_test

import (
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/pubsub"
)

func TestTopicFiltering(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		topics []string
		want   []int
	}{
		{"all topics", nil, []int{1, 2}},
		{"one topic", []string{"a"}, []int{1}},
		{"several", []string{"a", "b"}, []int{1, 2}},
		{"none match", []string{"z"}, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			bus := pubsub.New[int]()
			sub := bus.Subscribe(4, tt.topics...)
			bus.Publish("a", 1)
			bus.Publish("b", 2)
			sub.Close()
			var got []int
			for v := range sub.C() {
				got = append(got, v)
			}
			if len(got) != len(tt.want) {
				t.Fatalf("got %v, want %v", got, tt.want)
			}
			for i := range got {
				if got[i] != tt.want[i] {
					t.Fatalf("got %v, want %v", got, tt.want)
				}
			}
			if sub.Dropped() != 0 {
				t.Fatalf("dropped = %d", sub.Dropped())
			}
		})
	}
}

func TestDropOnFullQueue(t *testing.T) {
	t.Parallel()
	for _, buf := range []int{-1, 0, 1, 3} {
		var mu sync.Mutex
		var obsDrops, obsTotal int
		bus := pubsub.New[int](pubsub.WithObserver(func(_ string, dropped bool) {
			mu.Lock()
			defer mu.Unlock()
			obsTotal++
			if dropped {
				obsDrops++
			}
		}), nil)
		sub := bus.Subscribe(buf)
		for i := range 5 {
			bus.Publish("t", i)
		}
		want := max(5-max(buf, 0), 0)
		if got := sub.Dropped(); got != uint64(want) {
			t.Errorf("buf %d: dropped = %d, want %d", buf, got, want)
		}
		if obsTotal != 5 || obsDrops != want {
			t.Errorf("buf %d: observer total=%d drops=%d", buf, obsTotal, obsDrops)
		}
	}
}

func TestCloseIdempotent(t *testing.T) {
	t.Parallel()
	bus := pubsub.New[int]()
	sub := bus.Subscribe(1)
	bus.Publish("t", 1)
	sub.Close()
	sub.Close()
	if v, ok := <-sub.C(); !ok || v != 1 {
		t.Fatalf("queued event lost: %v %v", v, ok)
	}
	if _, ok := <-sub.C(); ok {
		t.Fatal("channel not closed")
	}
	bus.Publish("t", 2) // no panic, no delivery
}

func TestZeroValueAndNil(t *testing.T) {
	t.Parallel()
	var bus pubsub.Bus[int]
	bus.Publish("t", 1)
	sub := bus.Subscribe(1)
	bus.Publish("t", 2)
	if v := <-sub.C(); v != 2 {
		t.Fatalf("got %d", v)
	}
	var nb *pubsub.Bus[int]
	nb.Publish("t", 1)
}

func TestCloseZeroValueSub(t *testing.T) {
	t.Parallel()
	var s pubsub.Sub[int]
	s.Close() // no panic
	var np *pubsub.Sub[int]
	np.Close()
}

func TestStress(t *testing.T) {
	t.Parallel()
	bus := pubsub.New[int]()
	var wg sync.WaitGroup
	for range 4 {
		wg.Go(func() {
			for i := range 200 {
				sub := bus.Subscribe(2, "t")
				select {
				case <-sub.C():
				default:
				}
				if i%2 == 0 {
					sub.Close()
				}
				sub.Close()
			}
		})
	}
	for range 4 {
		wg.Go(func() {
			for i := range 1000 {
				bus.Publish("t", i)
			}
		})
	}
	wg.Wait()
}
