package workload_test

import (
	"context"
	"testing"
)

// The cost of the Runner itself: the platform is a fake.
func BenchmarkStart(b *testing.B) {
	e := newEnv(b)
	r := e.runner(b)
	for b.Loop() {
		w, err := r.Start(context.Background(), spec())
		if err != nil {
			b.Fatal(err)
		}
		if err := w.Close(context.Background()); err != nil {
			b.Fatal(err)
		}
		e.platform.launches, e.platform.profiles, e.access.starts = nil, nil, nil
		e.events.list = nil
	}
}
