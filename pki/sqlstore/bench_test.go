package sqlstore_test

import (
	"testing"
)

func BenchmarkLoad(b *testing.B) {
	s := newStore(b, openDB(b))
	must(b, s.Save(b.Context(), "d", make([]byte, 16<<10), 0))
	for b.Loop() {
		if _, _, err := s.Load(b.Context(), "d"); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkSave(b *testing.B) {
	s := newStore(b, openDB(b))
	doc := make([]byte, 16<<10)
	var version int64
	for b.Loop() {
		must(b, s.Save(b.Context(), "d", doc, version))
		version++
	}
}
