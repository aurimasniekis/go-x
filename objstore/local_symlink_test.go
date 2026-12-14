package objstore_test

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/objstore"
)

// symlinkStore returns a store whose folder holds the planted links "dirlink"
// (to a folder outside), "filelink" (to a file outside) and "inlink" (to an
// object inside), plus the outside folder and file.
func symlinkStore(t *testing.T) (l *objstore.Local, dir, outDir, outFile string) {
	t.Helper()
	base := t.TempDir()
	dir = filepath.Join(base, "store")
	outDir = filepath.Join(base, "outside")
	outFile = filepath.Join(base, "secret.txt")
	if err := os.MkdirAll(outDir, 0o700); err != nil {
		t.Fatal(err)
	}
	for p, c := range map[string]string{filepath.Join(outDir, "victim"): "keep", outFile: "secret"} {
		if err := os.WriteFile(p, []byte(c), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	var err error
	if l, err = objstore.NewLocal(dir); err != nil {
		t.Fatal(err)
	}
	mustPut(t, l, "real", []byte("inside"))
	for name, target := range map[string]string{"dirlink": outDir, "filelink": outFile, "inlink": "real"} {
		if err := os.Symlink(target, filepath.Join(dir, name)); err != nil {
			t.Skipf("symlinks unavailable: %v", err)
		}
	}
	return l, dir, outDir, outFile
}

func assertOutsideIntact(t *testing.T, outDir, outFile string) {
	t.Helper()
	for p, want := range map[string]string{filepath.Join(outDir, "victim"): "keep", outFile: "secret"} {
		if got, err := os.ReadFile(p); err != nil || string(got) != want {
			t.Fatalf("%s = %q, %v; want %q", p, got, err, want)
		}
	}
	if entries, _ := os.ReadDir(outDir); len(entries) != 1 {
		t.Fatalf("outside folder changed: %v", entries)
	}
}

func TestLocalSymlinksStayConfined(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	l, dir, outDir, outFile := symlinkStore(t)
	put := func(key string) error { return l.Put(ctx, key, strings.NewReader("x"), 1, "") }

	for _, key := range []string{"dirlink/victim", "dirlink/new", "dirlink/sub/new"} {
		if _, err := l.Open(ctx, key); !errors.Is(err, objstore.ErrInvalidKey) {
			t.Errorf("Open(%q) = %v, want ErrInvalidKey", key, err)
		}
		if _, err := l.Stat(ctx, key); !errors.Is(err, objstore.ErrInvalidKey) {
			t.Errorf("Stat(%q) = %v, want ErrInvalidKey", key, err)
		}
		if err := put(key); !errors.Is(err, objstore.ErrInvalidKey) {
			t.Errorf("Put(%q) = %v, want ErrInvalidKey", key, err)
		}
		if err := l.Rename(ctx, "real", key); !errors.Is(err, objstore.ErrInvalidKey) {
			t.Errorf("Rename(real, %q) = %v, want ErrInvalidKey", key, err)
		}
		if err := l.Rename(ctx, key, "moved"); !errors.Is(err, objstore.ErrInvalidKey) {
			t.Errorf("Rename(%q, moved) = %v, want ErrInvalidKey", key, err)
		}
	}
	for _, key := range []string{"dirlink/victim", "dirlink/sub/new"} {
		if err := l.Delete(ctx, key); !errors.Is(err, objstore.ErrInvalidKey) {
			t.Errorf("Delete(%q) = %v, want ErrInvalidKey", key, err)
		}
	}
	// A link to an outside file is not readable.
	if _, err := l.Open(ctx, "filelink"); !errors.Is(err, objstore.ErrInvalidKey) {
		t.Errorf("Open(filelink) = %v, want ErrInvalidKey", err)
	}
	if _, err := l.Stat(ctx, "filelink"); !errors.Is(err, objstore.ErrInvalidKey) {
		t.Errorf("Stat(filelink) = %v, want ErrInvalidKey", err)
	}
	if err := l.Rename(ctx, "filelink", "moved"); !errors.Is(err, objstore.ErrInvalidKey) {
		t.Errorf("Rename(filelink, moved) = %v, want ErrInvalidKey", err)
	}
	// Writing or deleting such a key only ever replaces or removes the link.
	if err := put("filelink"); err != nil {
		t.Errorf("Put(filelink) = %v", err)
	}
	assertOutsideIntact(t, outDir, outFile)
	if err := os.Remove(filepath.Join(dir, "filelink")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outFile, filepath.Join(dir, "filelink")); err != nil {
		t.Fatal(err)
	}
	if err := l.Delete(ctx, "filelink"); err != nil {
		t.Errorf("Delete(filelink) = %v", err)
	}
	if got := keysOf(t, l, ""); len(got) != 1 || got[0] != "real" {
		t.Errorf("List = %v, want [real]", got)
	}
	if got := keysOf(t, l, "dirlink/"); len(got) != 0 {
		t.Errorf("List(dirlink/) = %v, want nothing", got)
	}
	assertOutsideIntact(t, outDir, outFile)
}

func TestLocalSymlinkInsideStore(t *testing.T) {
	t.Parallel()
	l, _, _, _ := symlinkStore(t)
	if got := mustRead(t, l, "inlink"); string(got) != "inside" {
		t.Fatalf("read through an in-store link = %q", got)
	}
}

func TestLocalDirectoryRemoved(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	dir := filepath.Join(t.TempDir(), "store")
	l, err := objstore.NewLocal(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(dir); err != nil {
		t.Fatal(err)
	}
	if _, err := l.Open(ctx, "k"); err == nil || errors.Is(err, objstore.ErrNotFound) {
		t.Errorf("Open = %v, want a plain error", err)
	}
	if _, err := l.Stat(ctx, "k"); err == nil {
		t.Error("Stat succeeded")
	}
	if err := l.Put(ctx, "k", strings.NewReader("x"), 1, ""); err == nil {
		t.Error("Put succeeded")
	}
	if err := l.Delete(ctx, "k"); err == nil {
		t.Error("Delete succeeded")
	}
	if err := l.Rename(ctx, "a", "b"); err == nil {
		t.Error("Rename succeeded")
	}
	for _, err := range l.List(ctx, "") {
		if err == nil {
			t.Error("List yielded an object")
		}
	}
}
