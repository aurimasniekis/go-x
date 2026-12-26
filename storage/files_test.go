package storage_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/sqlitedb/sqlitetest"
	"github.com/aurimasniekis/go-x/storage"
)

// files lists the regular files and links under dir.
func files(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := fs.WalkDir(os.DirFS(dir), ".", func(path string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			out = append(out, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func TestFiles(t *testing.T) {
	t.Parallel()
	dir, outside := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(dir, "logs", "a.log"), "aaaa", 10*day)
	writeFile(t, filepath.Join(dir, "logs", "b.log"), "bb", 8*day)
	writeFile(t, filepath.Join(dir, "logs", "new.log"), "n", day)
	writeFile(t, filepath.Join(dir, "logs", "old.txt"), "txt", 30*day)
	writeFile(t, filepath.Join(dir, "logs", "sub.log", "c.log"), "c", 30*day)
	writeFile(t, filepath.Join(outside, "secret.log"), "secret", 30*day)
	if err := os.Symlink(filepath.Join(outside, "secret.log"), filepath.Join(dir, "logs", "link.log")); err != nil {
		t.Fatal(err)
	}
	s := newStorage(t, nil, dir, storage.Files("logs", ".log"))

	list, err := s.List(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	want := storage.Usage{Count: 3, Bytes: 7, Oldest: now.Add(-10 * day)}
	if got := list[0].Usage; got != want {
		t.Errorf("usage = %+v, want %+v", got, want)
	}

	preview, err := s.Cleanup(t.Context(), "c", 7*day, true)
	if err != nil {
		t.Fatal(err)
	}
	before := files(t, dir)
	got, err := s.CleanupBefore(t.Context(), "c", preview.Before, false)
	if err != nil {
		t.Fatal(err)
	}
	if preview.Count != 2 || preview.Bytes != 6 || got.Count != preview.Count || got.Bytes != preview.Bytes {
		t.Errorf("preview %+v, cleanup %+v", preview, got)
	}
	left := slices.DeleteFunc(before, func(p string) bool { return p == "logs/a.log" || p == "logs/b.log" })
	if after := files(t, dir); !slices.Equal(after, left) {
		t.Errorf("files left = %v, want %v", after, left)
	}
	if _, err := os.Stat(filepath.Join(outside, "secret.log")); err != nil {
		t.Errorf("the link target is gone: %v", err)
	}
}

func TestFilesDirectory(t *testing.T) {
	t.Parallel()
	dir, outside := t.TempDir(), t.TempDir()
	writeFile(t, filepath.Join(outside, "keep.log"), "keep", 30*day)
	writeFile(t, filepath.Join(dir, "plain"), "x", day)
	if err := os.Symlink(outside, filepath.Join(dir, "escape")); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name    string
		base    string
		sub     string
		wantErr bool
	}{
		{name: "link out of the directory", base: dir, sub: "escape", wantErr: true},
		{name: "through a link", base: dir, sub: "escape/deeper", wantErr: true},
		{name: "a file", base: dir, sub: "plain", wantErr: true},
		{name: "base is a file", base: filepath.Join(dir, "plain"), sub: ".", wantErr: true},
		{name: "missing", base: dir, sub: "nope"},
		{name: "missing base", base: filepath.Join(dir, "nope"), sub: "."},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s := newStorage(t, nil, tt.base, storage.Files(tt.sub, ".log"))
			list, err := s.List(t.Context())
			if (err != nil) != tt.wantErr || !tt.wantErr && list[0].Count != 0 {
				t.Errorf("List = %v, %v", list, err)
			}
			res, err := s.Cleanup(t.Context(), "c", day, false)
			if (err != nil) != tt.wantErr || res.Count != 0 {
				t.Errorf("Cleanup = %+v, %v", res, err)
			}
			if _, err := os.Stat(filepath.Join(outside, "keep.log")); err != nil {
				t.Error(err)
			}
		})
	}
}

func TestFilesKeepsDatabase(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t, sqlitetest.Name("app.db"))
	dir := filepath.Dir(db.Path())
	writeFile(t, filepath.Join(dir, "old.db"), "old", 30*day)
	if err := os.Chtimes(db.Path(), now.Add(-30*day), now.Add(-30*day)); err != nil {
		t.Fatal(err)
	}
	s := newStorage(t, db, dir, storage.Files(".", ".db"))
	res, err := s.Cleanup(t.Context(), "c", day, false)
	if err != nil || res.Count != 1 {
		t.Fatalf("Cleanup = %+v, %v", res, err)
	}
	if _, err := os.Stat(db.Path()); err != nil {
		t.Error(err)
	}
}

func TestFilesFailure(t *testing.T) {
	t.Parallel()
	boom := errors.New("boom")
	tests := []struct {
		name    string
		second  error
		wantErr error
		want    int64
	}{
		{name: "stops and reports", second: boom, wantErr: boom, want: 1},
		{name: "gone in between", second: fs.ErrNotExist, want: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for _, n := range []string{"a.log", "b.log", "c.log"} {
				writeFile(t, filepath.Join(dir, n), "xy", 2*day)
			}
			s := newStorage(t, nil, dir, storage.Files(".", ".log"))
			storage.SetRemove(s, "c", func(root *os.Root, name string) error {
				if name == "b.log" {
					return tt.second
				}
				return root.Remove(name)
			})
			res, err := s.Cleanup(t.Context(), "c", day, false)
			if !errors.Is(err, tt.wantErr) || res.Count != tt.want || res.Bytes != 2*tt.want {
				t.Errorf("Cleanup = %+v, %v", res, err)
			}
		})
	}
}

func TestFilesRemovedWhileWalking(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.log"), "a", 2*day)
	writeFile(t, filepath.Join(dir, "b.log"), "b", 2*day)
	s := newStorage(t, nil, dir, storage.Files(".", ".log"))
	storage.SetRemove(s, "c", func(root *os.Root, name string) error {
		if err := root.Remove("b.log"); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return root.Remove(name)
	})
	res, err := s.Cleanup(t.Context(), "c", day, false)
	if err != nil || res.Count != 1 {
		t.Fatalf("Cleanup = %+v, %v", res, err)
	}
}

func TestFilesKeepNewest(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name  string
		keep  int
		files map[string]time.Duration // name to age
		left  []string
	}{
		{
			name:  "off by default",
			files: map[string]time.Duration{"a.bak": 30 * day, "b.bak": 20 * day},
		},
		{
			name:  "all old, newest one stays",
			keep:  1,
			files: map[string]time.Duration{"a.bak": 20 * day, "b.bak": 30 * day, "c.bak": 40 * day},
			left:  []string{"a.bak"},
		},
		{
			name:  "all old, newest two stay",
			keep:  2,
			files: map[string]time.Duration{"a.bak": 40 * day, "b.bak": 20 * day, "c.bak": 30 * day},
			left:  []string{"b.bak", "c.bak"},
		},
		{
			name:  "equal times, last names stay",
			keep:  2,
			files: map[string]time.Duration{"b.bak": 30 * day, "d.bak": 30 * day, "a.bak": 30 * day, "c.bak": 30 * day},
			left:  []string{"c.bak", "d.bak"},
		},
		{
			name:  "recent files count",
			keep:  2,
			files: map[string]time.Duration{"a.bak": 30 * day, "b.bak": 20 * day, "c.bak": day},
			left:  []string{"b.bak", "c.bak"},
		},
		{
			name:  "fewer files than kept",
			keep:  5,
			files: map[string]time.Duration{"a.bak": 30 * day, "b.bak": 20 * day},
			left:  []string{"a.bak", "b.bak"},
		},
		{
			name:  "other files do not count",
			keep:  1,
			files: map[string]time.Duration{"a.bak": 30 * day, "b.bak": 20 * day, "z.txt": day},
			left:  []string{"b.bak", "z.txt"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			for name, age := range tt.files {
				writeFile(t, filepath.Join(dir, name), "xy", age)
			}
			s := newStorage(t, nil, dir, storage.Files(".", ".bak").KeepNewest(tt.keep))
			preview, err := s.Cleanup(t.Context(), "c", 7*day, true)
			if err != nil {
				t.Fatal(err)
			}
			if got := len(files(t, dir)); got != len(tt.files) {
				t.Fatalf("the preview left %d files of %d", got, len(tt.files))
			}
			res, err := s.CleanupBefore(t.Context(), "c", preview.Before, false)
			if err != nil {
				t.Fatal(err)
			}
			if got := files(t, dir); !slices.Equal(got, tt.left) {
				t.Errorf("files left = %v, want %v", got, tt.left)
			}
			removed := int64(len(tt.files) - len(tt.left))
			if res.Count != removed || res.Bytes != 2*removed || preview.Count != removed || preview.Bytes != res.Bytes {
				t.Errorf("preview %+v, cleanup %+v, want %d removed", preview, res, removed)
			}
		})
	}
}

// Links and the database are not files of the source, so they take none of
// the kept places.
func TestFilesKeepNewestSkips(t *testing.T) {
	t.Parallel()
	db := sqlitetest.Open(t, sqlitetest.Name("app.db"))
	dir := filepath.Dir(db.Path())
	writeFile(t, filepath.Join(dir, "a.db"), "a", 30*day)
	writeFile(t, filepath.Join(dir, "b.db"), "b", 20*day)
	if err := os.Symlink(filepath.Join(dir, "a.db"), filepath.Join(dir, "z.db")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(db.Path(), now, now); err != nil {
		t.Fatal(err)
	}
	s := newStorage(t, db, dir, storage.Files(".", ".db").KeepNewest(1))
	res, err := s.Cleanup(t.Context(), "c", day, false)
	if err != nil || res.Count != 1 {
		t.Fatalf("Cleanup = %+v, %v", res, err)
	}
	if _, err := os.Stat(filepath.Join(dir, "b.db")); err != nil {
		t.Error(err)
	}
}

func TestFilesKeepNewestCanceled(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.log"), "a", 2*day)
	s := newStorage(t, nil, dir, storage.Files(".", ".log").KeepNewest(1))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Cleanup(ctx, "c", day, false); !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v", err)
	}
}

func TestFilesCanceled(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "a.log"), "a", 2*day)
	s := newStorage(t, nil, dir, storage.Files(".", ".log"))
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := s.Cleanup(ctx, "c", day, false); !errors.Is(err, context.Canceled) {
		t.Errorf("error = %v", err)
	}
}
