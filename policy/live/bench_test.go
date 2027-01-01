package live_test

import (
	"testing"

	"github.com/aurimasniekis/go-x/policy/live"
)

func benchValue(b *testing.B) *live.Value[string] {
	b.Helper()

	src := &source{}
	src.set(1, "r1", "one")

	v := newValue(b, src.load)
	confirm(b, v)

	return v
}

func BenchmarkGet(b *testing.B) {
	v := benchValue(b)

	for b.Loop() {
		if _, err := v.Get(); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkGetParallel(b *testing.B) {
	v := benchValue(b)

	b.RunParallel(func(pb *testing.PB) {
		for pb.Next() {
			if _, err := v.Get(); err != nil {
				b.Error(err)

				return
			}
		}
	})
}
