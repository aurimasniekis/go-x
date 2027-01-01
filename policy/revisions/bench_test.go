package revisions_test

import (
	"errors"
	"strconv"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/policy/revisions"
	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
)

func BenchmarkAppend(b *testing.B) {
	s, _ := newStore(b, sqlitetest.TxMax(0))
	content := []byte(strings.Repeat("a", 4096))
	var latest int64
	for b.Loop() {
		if _, err := s.Append(b.Context(), revisions.Draft{Name: "a", Content: content}, latest); err != nil {
			b.Fatal(err)
		}
		latest++
	}
}

func BenchmarkActivate(b *testing.B) {
	s, _ := newStore(b, sqlitetest.TxMax(0))
	add(b, s, "a", strings.Repeat("a", 4096))
	var expect int64
	for b.Loop() {
		activate(b, s, "a", 1, expect)
		expect = 1
	}
}

func BenchmarkLoad(b *testing.B) {
	s, _ := newStore(b, sqlitetest.TxMax(0))
	add(b, s, "a", strings.Repeat("a", 4096))
	held := activate(b, s, "a", 1, 0)
	b.Run("unchanged", func(b *testing.B) {
		for b.Loop() {
			if _, _, err := s.Load(b.Context(), "a", held); !errors.Is(err, revisions.ErrUnchanged) {
				b.Fatal(err)
			}
		}
	})
	b.Run("changed", func(b *testing.B) {
		for b.Loop() {
			if _, _, err := s.Load(b.Context(), "a", revisions.Head{}); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkReport(b *testing.B) {
	s, _, _ := newFollowed(b)
	f := serving("a", publish(b, s, "a", "v1"))
	for b.Loop() {
		report(b, s, f)
	}
}

func BenchmarkConverged(b *testing.B) {
	s, _, _ := newFollowed(b)
	head := publish(b, s, "a", "v1")
	for i := range 100 {
		report(b, s, serving("f"+strconv.Itoa(i), head))
	}
	for b.Loop() {
		if _, err := s.Converged(b.Context(), "a", head.Sequence); err != nil {
			b.Fatal(err)
		}
	}
}
