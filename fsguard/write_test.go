package fsguard_test

import (
	"bytes"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/aurimasniekis/go-x/fsguard"
)

func TestWriteFileSync(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		old  []byte // nil: no existing file
		data []byte
		perm os.FileMode
	}{
		{"new file", nil, []byte("hello"), 0o600},
		{"replace", []byte("old content, longer"), []byte("new"), 0o640},
		{"empty", []byte("x"), nil, 0o600},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			p := filepath.Join(dir, "f")
			if tt.old != nil {
				if err := os.WriteFile(p, tt.old, 0o644); err != nil { //nolint:gosec // overwriting a world-readable file
					t.Fatal(err)
				}
			}
			if err := fsguard.WriteFileSync(p, tt.data, tt.perm); err != nil {
				t.Fatal(err)
			}
			got, err := os.ReadFile(p)
			if err != nil || !bytes.Equal(got, tt.data) {
				t.Fatalf("content = %q, %v", got, err)
			}
			if fi, _ := os.Stat(p); runtime.GOOS != "windows" && fi.Mode().Perm() != tt.perm {
				t.Fatalf("mode = %v, want %v", fi.Mode().Perm(), tt.perm)
			}
			ents, _ := os.ReadDir(dir)
			if len(ents) != 1 {
				t.Fatalf("leftover files: %v", ents)
			}
		})
	}
}

func TestWriteFileSyncErrors(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	// Renaming a file over a non-empty directory fails; the temp file must go.
	target := filepath.Join(dir, "target")
	if err := os.MkdirAll(filepath.Join(target, "child"), 0o700); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		path string
	}{
		{"missing directory", filepath.Join(dir, "none", "f")},
		{"target is directory", target},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if err := fsguard.WriteFileSync(tt.path, []byte("x"), 0o600); err == nil {
				t.Fatal("want error")
			}
		})
	}
	ents, _ := os.ReadDir(dir)
	if len(ents) != 1 {
		t.Fatalf("leftover files: %v", ents)
	}
}

func TestFsyncDir(t *testing.T) {
	t.Parallel()
	if err := fsguard.FsyncDir(t.TempDir()); err != nil {
		t.Skipf("directory sync unsupported here: %v", err)
	}
	if err := fsguard.FsyncDir(filepath.Join(t.TempDir(), "none")); err == nil {
		t.Fatal("want error for a missing directory")
	}
}
