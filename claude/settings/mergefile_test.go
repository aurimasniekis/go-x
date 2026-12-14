package settings_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"testing"

	"github.com/aurimasniekis/go-x/claude/settings"
)

func TestMergeFile(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		existing string // "" means no file
		patch    any
		want     map[string]any
	}{
		{
			name:  "creates a missing file",
			patch: map[string]any{"theme": "dark"},
			want:  map[string]any{"theme": "dark"},
		},
		{
			name:     "keeps unknown keys and merges objects",
			existing: `{"userID":"u1","projects":{"/a":{"x":1}},"list":[1,2]}`,
			patch:    map[string]any{"projects": map[string]any{"/b": map[string]any{"y": 2}}, "list": []int{3}},
			want: map[string]any{
				"userID":   "u1",
				"projects": map[string]any{"/a": map[string]any{"x": 1.0}, "/b": map[string]any{"y": 2.0}},
				"list":     []any{3.0},
			},
		},
		{
			name:     "takes a struct patch",
			existing: `{"keep":true}`,
			patch:    settings.State{Theme: "light"},
			want:     map[string]any{"keep": true, "theme": "light"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := realTempDir(t)
			if tt.existing != "" {
				writeFile(t, dir, "sub/state.json", tt.existing)
			}
			if err := settings.MergeFile(t.Context(), nil, dir, "sub/state.json", tt.patch); err != nil {
				t.Fatal(err)
			}
			if got := readJSON(t, dir, "sub/state.json"); !reflect.DeepEqual(got, tt.want) {
				t.Errorf("got %v, want %v", got, tt.want)
			}
			if exists(t, dir, "launch/manifest.json") {
				t.Error("MergeFile wrote a manifest")
			}
			info, err := os.Stat(filepath.Join(dir, "sub", "state.json"))
			if err != nil {
				t.Fatal(err)
			}
			if info.Mode().Perm() != 0o600 {
				t.Errorf("mode %v, want 0600", info.Mode().Perm())
			}
		})
	}
}

func TestMergeFileKeepsAppliedFiles(t *testing.T) {
	t.Parallel()
	dir := realTempDir(t)
	tree := treeOf(t, settings.ApplyReplace, map[string]string{"agents/a.md": "x"})
	if err := settings.Apply(t.Context(), nil, dir, tree); err != nil {
		t.Fatal(err)
	}
	if err := settings.MergeFile(t.Context(), nil, dir, ".claude.json", map[string]any{"a": 1}); err != nil {
		t.Fatal(err)
	}
	if !exists(t, dir, "agents/a.md") {
		t.Error("MergeFile removed an applied file")
	}
}

func TestMergeFileErrors(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		cancel   bool
		dir      func(t *testing.T) string
		file     string
		existing string
		patch    any
		want     error
	}{
		{name: "relative dir", dir: func(*testing.T) string { return "rel" }, file: "a.json", patch: map[string]any{}, want: settings.ErrPath},
		{name: "escaping name", file: "../a.json", patch: map[string]any{}, want: settings.ErrPath},
		{name: "reserved manifest", file: "launch/manifest.json", patch: map[string]any{}, want: settings.ErrPath},
		{name: "array patch", file: "a.json", patch: []int{1}, want: settings.ErrNotObject},
		{name: "null patch", file: "a.json", patch: nil, want: settings.ErrNotObject},
		{name: "existing not an object", file: "a.json", existing: "[1]", patch: map[string]any{}, want: settings.ErrNotObject},
		{name: "unencodable patch", file: "a.json", patch: func() {}},
		{name: "canceled", cancel: true, file: "a.json", patch: map[string]any{}, want: context.Canceled},
		{
			name: "symlink leaves dir",
			dir: func(t *testing.T) string {
				t.Helper()
				dir := realTempDir(t)
				if err := os.Symlink(realTempDir(t), filepath.Join(dir, "out")); err != nil {
					t.Fatal(err)
				}
				return dir
			},
			file: "out/a.json", patch: map[string]any{}, want: settings.ErrPath,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := ""
			if tt.dir != nil {
				dir = tt.dir(t)
			} else {
				dir = realTempDir(t)
			}
			if tt.existing != "" {
				writeFile(t, dir, tt.file, tt.existing)
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			if tt.cancel {
				cancel()
			}
			err := settings.MergeFile(ctx, nil, dir, tt.file, tt.patch)
			if err == nil {
				t.Fatal("no error")
			}
			if tt.want != nil && !errors.Is(err, tt.want) {
				t.Errorf("error %v, want %v", err, tt.want)
			}
		})
	}
}

// A second Apply removes the keys an earlier one owned and keeps what
// Claude Code wrote in between.
func TestApplyOwnKeysSecondApplyRemovesEarlierKeys(t *testing.T) {
	t.Parallel()
	dir := realTempDir(t)
	first := treeOf(t, settings.ApplyOwnKeys, map[string]string{"settings.json": `{"model":"opus","hooks":{"Stop":[]},"env":{"A":"1"}}`})
	if err := settings.Apply(t.Context(), nil, dir, first); err != nil {
		t.Fatal(err)
	}
	writeFile(t, dir, "settings.json", `{"model":"opus","hooks":{"Stop":[]},"env":{"A":"1"},"tui":"default"}`)
	second := treeOf(t, settings.ApplyOwnKeys, map[string]string{"settings.json": `{"model":"sonnet"}`})
	if err := settings.Apply(t.Context(), nil, dir, second); err != nil {
		t.Fatal(err)
	}
	want := map[string]any{"model": "sonnet", "tui": "default"}
	if got := readJSON(t, dir, "settings.json"); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
}
