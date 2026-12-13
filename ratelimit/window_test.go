package ratelimit_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/ratelimit"
)

func TestWindowAllow(t *testing.T) {
	t.Parallel()
	clk := newClock()
	w := ratelimit.NewWindow(2, time.Minute, ratelimit.WithClock(clk.Now))
	steps := []step{
		{key: "a", ok: true},
		{advance: 10 * time.Second, key: "a", ok: true},
		{advance: 20 * time.Second, key: "a", retry: 30 * time.Second},
		{key: "b", ok: true},
		{advance: 30 * time.Second, key: "a", ok: true},
		{key: "a", ok: true},
		{key: "a", retry: time.Minute},
	}
	for i, s := range steps {
		clk.Advance(s.advance)
		ok, retry := w.Allow(s.key)
		if ok != s.ok || retry != s.retry {
			t.Fatalf("step %d: Allow(%q) = %v, %v; want %v, %v", i, s.key, ok, retry, s.ok, s.retry)
		}
	}
}

func TestWindowZeroValue(t *testing.T) {
	t.Parallel()
	var w ratelimit.Window
	if ok, retry := w.Allow("k"); ok || retry != ratelimit.Forever {
		t.Fatalf("zero Window Allow = %v, %v; want false, Forever", ok, retry)
	}
}

func TestWindowKeyFlood(t *testing.T) {
	t.Parallel()
	clk := newClock()
	w := ratelimit.NewWindow(1, time.Minute, ratelimit.WithMaxKeys(10), ratelimit.WithClock(clk.Now))
	w.Allow("victim")
	allowed := 0
	for i := range 1000 {
		if ok, _ := w.Allow(fmt.Sprintf("flood-%d", i)); ok {
			allowed++
		}
		if i%100 == 0 {
			clk.Advance(time.Second)
		}
	}
	if allowed != 9+1 {
		t.Fatalf("flood keys allowed %d times; want 10 (9 slots and the overflow window)", allowed)
	}
	if ok, _ := w.Allow("victim"); ok {
		t.Fatal("victim was reset by the flood")
	}
	clk.Advance(time.Minute)
	for i := range 10 {
		if ok, _ := w.Allow(fmt.Sprintf("late-%d", i)); !ok {
			t.Fatalf("late key %d refused after every window expired", i)
		}
	}
}

func TestWindowPanics(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		fn   func()
	}{
		{"zero limit", func() { ratelimit.NewWindow(0, time.Second) }},
		{"zero period", func() { ratelimit.NewWindow(1, 0) }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			defer func() {
				if recover() == nil {
					t.Fatal("did not panic")
				}
			}()
			tt.fn()
		})
	}
}
