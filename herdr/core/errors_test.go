package core_test

import (
	"errors"
	"fmt"
	"testing"

	"github.com/aurimasniekis/go-x/herdr/core"
)

func TestErrorString(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		err  *core.Error
		want string
	}{
		{
			name: "full",
			err:  &core.Error{Method: "terminal.get", Code: -32000, Kind: core.KindNotFound, Message: "no terminal t9", Hint: "see `hc ls --all`"},
			want: "core: terminal.get: not_found: no terminal t9 (see `hc ls --all`)",
		},
		{
			name: "no hint",
			err:  &core.Error{Method: "doc.set", Kind: core.KindConflict, Message: "version 3"},
			want: "core: doc.set: conflict: version 3",
		},
		{
			name: "no kind",
			err:  &core.Error{Code: -32603},
			want: "core: code -32603",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := tt.err.Error(); got != tt.want {
				t.Fatalf("got %q, want %q", got, tt.want)
			}
		})
	}
}

func TestKindOf(t *testing.T) {
	t.Parallel()
	wrapped := fmt.Errorf("outer: %w", &core.Error{Kind: core.KindLive})
	if got := core.KindOf(wrapped); got != core.KindLive {
		t.Fatalf("KindOf = %q", got)
	}
	if got := core.KindOf(errors.New("plain")); got != "" {
		t.Fatalf("KindOf(plain) = %q", got)
	}
	if got := core.KindOf(nil); got != "" {
		t.Fatalf("KindOf(nil) = %q", got)
	}
}
