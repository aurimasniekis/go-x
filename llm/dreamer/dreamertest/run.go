package dreamertest

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/llm/dreamer"
)

// Appender adds one evidence item with the given text to the data behind a
// source under test. Texts are short single lines without a newline.
type Appender func(t *testing.T, text string)

// Run is the conformance suite for a [dreamer.Source]. newSource returns a
// fresh, empty source and a function that appends an item to it.
//
// It checks that an empty source yields nothing, that appended items come in
// order with unique IDs, that resuming from a returned cursor yields only
// later items, that the same cursor yields the same items again, that the
// budget bounds the returned text (an oversized first item is cut, never
// skipped), and that a canceled context fails the call.
func Run(t *testing.T, newSource func(t *testing.T) (dreamer.Source, Appender)) {
	t.Helper()
	t.Run("empty", func(t *testing.T) {
		src, _ := newSource(t)
		items, _, err := src.Next(t.Context(), nil, 1<<20)
		if err != nil || len(items) != 0 {
			t.Fatalf("empty source: %d items, %v", len(items), err)
		}
		if src.Name() == "" {
			t.Fatal("empty Name")
		}
	})
	t.Run("order and resume", func(t *testing.T) {
		src, add := newSource(t)
		add(t, "first fact")
		add(t, "second fact")
		items, cur, err := src.Next(t.Context(), nil, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		if got := texts(items); !contains(got, "first fact", "second fact") {
			t.Fatalf("items = %q", got)
		}
		ids := map[string]bool{}
		for _, it := range items {
			if it.ID == "" || ids[it.ID] {
				t.Fatalf("empty or repeated ID %q", it.ID)
			}
			ids[it.ID] = true
		}
		again, _, err := src.Next(t.Context(), nil, 1<<20)
		if err != nil || !slices.Equal(texts(again), texts(items)) {
			t.Fatalf("same cursor gave %q, %v", texts(again), err)
		}
		add(t, "third fact")
		more, _, err := src.Next(t.Context(), cur, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		got := strings.Join(texts(more), "|")
		if !strings.Contains(got, "third fact") || strings.Contains(got, "first fact") {
			t.Fatalf("after resume: %q", got)
		}
	})
	t.Run("budget", func(t *testing.T) {
		src, add := newSource(t)
		add(t, strings.Repeat("a", 100))
		add(t, strings.Repeat("b", 100))
		items, cur, err := src.Next(t.Context(), nil, 150)
		if err != nil {
			t.Fatal(err)
		}
		if n := size(items); n > 150 || n == 0 {
			t.Fatalf("budget 150: got %d bytes", n)
		}
		rest, _, err := src.Next(t.Context(), cur, 1<<20)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(strings.Join(texts(rest), ""), "bbbb") {
			t.Fatalf("the item over the budget was skipped: %q", texts(rest))
		}
		cutItems, _, err := src.Next(t.Context(), nil, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(cutItems) == 0 || size(cutItems) > 10 {
			t.Fatalf("oversized first item: %d items, %d bytes", len(cutItems), size(cutItems))
		}
	})
	t.Run("canceled", func(t *testing.T) {
		src, add := newSource(t)
		add(t, "fact")
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		if _, _, err := src.Next(ctx, nil, 1<<20); err == nil {
			t.Fatal("a canceled context did not fail")
		}
	})
}

func texts(items []dreamer.Evidence) []string {
	out := make([]string, len(items))
	for i, it := range items {
		out[i] = it.Text
	}
	return out
}

func size(items []dreamer.Evidence) int {
	n := 0
	for _, it := range items {
		n += len(it.Text)
	}
	return n
}

// contains reports whether the texts contain want in order.
func contains(got []string, want ...string) bool {
	all := strings.Join(got, "\n")
	at := 0
	for _, w := range want {
		i := strings.Index(all[at:], w)
		if i < 0 {
			return false
		}
		at += i + len(w)
	}
	return true
}
