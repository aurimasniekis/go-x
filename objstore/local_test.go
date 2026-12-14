package objstore_test

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/objstore"
	"github.com/aurimasniekis/go-x/objstore/storetest"
)

func TestLocalConformance(t *testing.T) {
	t.Parallel()
	storetest.Run(t, func(t *testing.T) objstore.Store {
		t.Helper()
		return newLocal(t)
	})
}

func TestNewLocal(t *testing.T) {
	t.Parallel()
	file := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		dir     string
		wantErr error
		failing bool
	}{
		{name: "empty", dir: "", wantErr: objstore.ErrInvalidOption},
		{name: "new nested directory", dir: filepath.Join(t.TempDir(), "a", "b")},
		{name: "a file", dir: file, failing: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			_, err := objstore.NewLocal(tt.dir)
			switch {
			case tt.wantErr != nil && !errors.Is(err, tt.wantErr):
				t.Fatalf("NewLocal(%q) = %v, want %v", tt.dir, err, tt.wantErr)
			case tt.failing && err == nil:
				t.Fatalf("NewLocal(%q) succeeded", tt.dir)
			case tt.wantErr == nil && !tt.failing && err != nil:
				t.Fatalf("NewLocal(%q): %v", tt.dir, err)
			}
		})
	}
}

func TestLocalLayout(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	l, err := objstore.NewLocal(dir)
	if err != nil {
		t.Fatal(err)
	}
	mustPut(t, l, "a/b/c.txt", []byte("hi"))
	if got, err := os.ReadFile(filepath.Join(dir, "a", "b", "c.txt")); err != nil || string(got) != "hi" {
		t.Fatalf("file on disk = %q, %v", got, err)
	}
	// A failed put leaves neither the object, nor its folders, nor temp files.
	err = l.Put(t.Context(), "x/y/z", strings.NewReader("data"), 4, sumOf([]byte("other")))
	if !errors.Is(err, objstore.ErrChecksum) {
		t.Fatalf("Put = %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "x")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a failed put left its folder: %v", err)
	}
	if left, _ := os.ReadDir(filepath.Join(dir, ".objstore-tmp")); len(left) != 0 {
		t.Fatalf("temp files left behind: %v", left)
	}
	// Deleting the last object prunes its folders but keeps the root.
	if err := l.Delete(t.Context(), "a/b/c.txt"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "a")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty folders were not pruned: %v", err)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal(err)
	}
}

func TestLocalReservedAndConflicts(t *testing.T) {
	t.Parallel()
	l := newLocal(t)
	if err := l.Put(t.Context(), ".objstore-tmp/x", strings.NewReader("x"), 1, ""); !errors.Is(err, objstore.ErrInvalidKey) {
		t.Fatalf("Put into the reserved folder: %v", err)
	}
	mustPut(t, l, "obj", []byte("x"))
	if err := l.Put(t.Context(), "obj/child", strings.NewReader("x"), 1, ""); err == nil {
		t.Fatal("Put below an object succeeded")
	}
	// The tmp folder never shows in listings.
	mustPut(t, l, "a", []byte("1"))
	if got := keysOf(t, l, ""); len(got) != 2 {
		t.Fatalf("List = %v", got)
	}
}

func TestLocalPutTooLong(t *testing.T) {
	t.Parallel()
	l := newLocal(t)
	err := l.Put(t.Context(), "k", strings.NewReader("123456"), 3, "")
	if !errors.Is(err, objstore.ErrSize) {
		t.Fatalf("Put of 6 bytes declared as 3: %v, want ErrSize", err)
	}
	if err := l.Put(t.Context(), "k", strings.NewReader(""), -1, ""); !errors.Is(err, objstore.ErrSize) {
		t.Fatalf("Put with a negative size: %v, want ErrSize", err)
	}
}

func TestLocalOpenDirectory(t *testing.T) {
	t.Parallel()
	l := newLocal(t)
	mustPut(t, l, "d/f", []byte("x"))
	if _, err := l.Open(t.Context(), "d"); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("Open of a folder: %v, want ErrNotFound", err)
	}
	if _, err := l.Open(t.Context(), "d/f/x"); !errors.Is(err, objstore.ErrNotFound) {
		t.Fatalf("Open below a file: %v, want ErrNotFound", err)
	}
}

func FuzzLocalKeys(f *testing.F) {
	for _, s := range []string{"a", "a/b", "../x", "a/../../x", "/abs", "a//b", ".", "..", "x\x00y", ".objstore-tmp/k", "ünï/ö"} {
		f.Add(s)
	}
	dir := f.TempDir()
	l, err := objstore.NewLocal(filepath.Join(dir, "root"))
	if err != nil {
		f.Fatal(err)
	}
	f.Fuzz(func(t *testing.T, key string) {
		data := []byte("fuzz")
		err := l.Put(t.Context(), key, bytes.NewReader(data), int64(len(data)), sumOf(data))
		if err != nil {
			return // invalid keys and filesystem conflicts are refused
		}
		if !utf8.ValidString(key) {
			t.Fatalf("accepted the invalid UTF-8 key %q", key)
		}
		// Nothing may have been written outside the root.
		entries, _ := os.ReadDir(dir)
		if len(entries) != 1 {
			t.Fatalf("key %q wrote outside the store directory: %v", key, entries)
		}
		if got := mustRead(t, l, key); !bytes.Equal(got, data) {
			t.Fatalf("key %q read back %q", key, got)
		}
		if err := l.Delete(t.Context(), key); err != nil {
			t.Fatalf("Delete(%q): %v", key, err)
		}
	})
}
