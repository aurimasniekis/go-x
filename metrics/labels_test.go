package metrics_test

import (
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/metrics"
)

type kind string

func TestEnum(t *testing.T) {
	t.Parallel()
	e := metrics.NewEnum[kind]("shell", "exec", "")
	tests := []struct{ in, want string }{
		{"shell", "shell"},
		{"exec", "exec"},
		{"Shell", metrics.Other},
		{"", metrics.Other},
		{"sftp", metrics.Other},
	}
	for _, tt := range tests {
		if got := e.Value(tt.in); got != tt.want {
			t.Errorf("Value(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
	if got := strings.Join(e.Values(), ","); got != "exec,shell" {
		t.Errorf("Values() = %q", got)
	}
	var zero metrics.Enum
	if zero.Value("shell") != metrics.Other || len(zero.Values()) != 0 {
		t.Error("zero Enum admits values")
	}
}

func TestBounded(t *testing.T) {
	t.Parallel()
	b := metrics.NewBounded(2, func(s string) bool { return strings.HasPrefix(s, "/") })
	tests := []struct{ in, want string }{
		{"/a", "/a"},
		{"nope", metrics.Other},
		{"", metrics.Other},
		{"/bad\nline", metrics.Other},
		{"/\xff", metrics.Other},
		{"/" + strings.Repeat("x", metrics.MaxValueLen), metrics.Other},
		{"/b", "/b"},
		{"/c", metrics.Other},
		{"/a", "/a"},
	}
	for _, tt := range tests {
		if got := b.Value(tt.in); got != tt.want {
			t.Errorf("Value(%q) = %q, want %q", tt.in, got, tt.want)
		}
	}
	if b.Len() != 2 {
		t.Errorf("Len() = %d, want 2", b.Len())
	}
	if got := metrics.NewBounded(0, nil).Value("x"); got != metrics.Other {
		t.Errorf("limit 0 admitted %q", got)
	}
	if got := metrics.NewBounded(1, nil).Value("ünïcode ok"); got != "ünïcode ok" {
		t.Errorf("nil check refused %q", got)
	}
}

func TestBoundedRace(t *testing.T) {
	t.Parallel()
	const limit = 10
	b := metrics.NewBounded(limit, nil)
	var wg sync.WaitGroup
	for w := range 8 {
		wg.Go(func() {
			for i := range 50 {
				_ = b.Value(fmt.Sprintf("v%d", (w*50+i)%25))
			}
		})
	}
	wg.Wait()
	if b.Len() != limit {
		t.Errorf("Len() = %d, want %d", b.Len(), limit)
	}
}
