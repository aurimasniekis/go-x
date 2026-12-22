package sqlbackup

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// TestCopyInRoot covers the fallback for file systems without hard links.
func TestCopyInRoot(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "a"), []byte("content"), 0o600); err != nil {
		t.Fatal(err)
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()
	if err := copyInRoot(root, "a", "b"); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(dir, "b"))
	if err != nil || string(got) != "content" {
		t.Errorf("copy = %q, %v", got, err)
	}
	for _, tt := range []struct{ from, to string }{{"a", "b"}, {"none", "c"}} {
		if err := copyInRoot(root, tt.from, tt.to); err == nil {
			t.Errorf("copy %s to %s succeeded", tt.from, tt.to)
		}
	}
	if err := root.Mkdir("d", 0o700); err != nil {
		t.Fatal(err)
	}
	if err := copyInRoot(root, "d", "e"); err == nil {
		t.Error("copied a directory")
	}
}

func TestPublish(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	tmp, dst := filepath.Join(dir, "tmp"), filepath.Join(dir, "dst")
	if err := os.WriteFile(tmp, []byte("new"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := publish(tmp, dst); err != nil {
		t.Fatal(err)
	}
	if err := publish(tmp, dst); !errors.Is(err, ErrExists) {
		t.Errorf("publish over a file = %v", err)
	}
	// A directory cannot be hard linked, so this takes the rename path.
	sub := filepath.Join(dir, "sub")
	if err := os.Mkdir(sub, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := publish(sub, filepath.Join(dir, "moved")); err != nil {
		t.Errorf("publish by rename = %v", err)
	}
	if err := publish(filepath.Join(dir, "none"), filepath.Join(dir, "other")); err == nil {
		t.Error("published a missing file")
	}
}
