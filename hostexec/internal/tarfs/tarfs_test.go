package tarfs_test

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"io/fs"
	"maps"
	"slices"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/aurimasniekis/go-x/hostexec/internal/tarfs"
)

type file struct {
	mode fs.FileMode
	data string
	dir  bool
}

// readTar returns the entries of a tar stream by name.
func readTar(t *testing.T, data []byte) map[string]file {
	t.Helper()
	got := map[string]file{}
	tr := tar.NewReader(bytes.NewReader(data))
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return got
		}
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		got[hdr.Name] = file{mode: fs.FileMode(hdr.Mode), data: string(body), dir: hdr.Typeflag == tar.TypeDir}
	}
}

func TestWrite(t *testing.T) {
	t.Parallel()
	fsys := fstest.MapFS{
		"a.json":   {Data: []byte("{}"), Mode: 0o644},
		"secret":   {Data: []byte("s"), Mode: 0o600},
		"none":     {Data: []byte("n")},
		"sub/x/y":  {Data: []byte("deep"), Mode: 0o755},
		"open":     {Mode: fs.ModeDir | 0o755},
		"setuid":   {Data: []byte("u"), Mode: fs.ModeSetuid | 0o755},
		"readonly": {Mode: fs.ModeDir | 0o555},
	}
	var buf bytes.Buffer
	if err := tarfs.Write(&buf, fsys); err != nil {
		t.Fatal(err)
	}
	want := map[string]file{
		"a.json":    {mode: 0o644, data: "{}"},
		"secret":    {mode: 0o600, data: "s"},
		"none":      {mode: 0o600, data: "n"},
		"sub/":      {mode: 0o700, dir: true},
		"sub/x/":    {mode: 0o700, dir: true},
		"sub/x/y":   {mode: 0o755, data: "deep"},
		"open/":     {mode: 0o755, dir: true},
		"setuid":    {mode: 0o755, data: "u"},
		"readonly/": {mode: 0o700, dir: true},
	}
	got := readTar(t, buf.Bytes())
	if !maps.Equal(got, want) {
		t.Errorf("got  %v\nwant %v", got, want)
	}
	if root, err := tarfs.RootMode(fsys); err != nil || root != 0o700 {
		t.Errorf("RootMode = %o, %v", root, err)
	}
}

func TestWalkRejects(t *testing.T) {
	t.Parallel()
	for name, f := range map[string]*fstest.MapFile{
		"symlink": {Data: []byte("x"), Mode: fs.ModeSymlink},
		"fifo":    {Mode: fs.ModeNamedPipe},
	} {
		err := tarfs.Write(io.Discard, fstest.MapFS{"ok": {}, name: f})
		if !errors.Is(err, tarfs.ErrType) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if _, err := tarfs.RootMode(fstest.MapFS{".": {Data: []byte("file")}}); !errors.Is(err, tarfs.ErrType) {
		t.Errorf("file root: %v", err)
	}
}

// hostile lists one entry with a name no honest fs.FS has.
type hostile struct {
	fstest.MapFS
	name string
}

func (h hostile) ReadDir(name string) ([]fs.DirEntry, error) {
	if name != "." {
		return h.MapFS.ReadDir(name)
	}
	return []fs.DirEntry{fs.FileInfoToDirEntry(fakeInfo(h.name))}, nil
}

type fakeInfo string

func (n fakeInfo) Name() string     { return string(n) }
func (fakeInfo) Size() int64        { return 1 }
func (fakeInfo) Mode() fs.FileMode  { return 0o644 }
func (fakeInfo) ModTime() time.Time { return time.Time{} }
func (fakeInfo) IsDir() bool        { return false }
func (fakeInfo) Sys() any           { return nil }

func TestWalkHostileNames(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"../evil", "a/b", "..", "/abs"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := tarfs.Walk(hostile{MapFS: fstest.MapFS{"ok": {}}, name: name}, func(tarfs.Entry) error { return nil })
			if !errors.Is(err, tarfs.ErrName) {
				t.Errorf("Walk = %v, want ErrName", err)
			}
		})
	}
}

// shrinking reports a larger size than it can read, like a file that
// shrinks while being copied.
type shrinking struct{ fstest.MapFS }

func (s shrinking) Open(name string) (fs.File, error) {
	f, err := s.MapFS.Open(name)
	if err != nil || name == "." {
		return f, err
	}
	return &short{File: f}, nil
}

type short struct{ fs.File }

func (s *short) Read(p []byte) (int, error) { return 0, io.EOF }

func TestWriteShortFile(t *testing.T) {
	t.Parallel()
	err := tarfs.Write(io.Discard, shrinking{fstest.MapFS{"f": {Data: []byte("data")}}})
	if err == nil {
		t.Error("a file shorter than its size was accepted")
	}
}

// FuzzTar checks that names, modes and contents survive the tar stream.
func FuzzTar(f *testing.F) {
	f.Add("a", "b/c", []byte("data"), uint16(0o644))
	f.Add("x y", "é/'q'", []byte{0, 255}, uint16(0))
	f.Fuzz(func(t *testing.T, name1, name2 string, data []byte, perm uint16) {
		for _, n := range []string{name1, name2} {
			if !fs.ValidPath(n) || n == "." {
				t.Skip()
			}
		}
		if strings.HasPrefix(name1, name2+"/") || strings.HasPrefix(name2, name1+"/") {
			t.Skip("a file cannot also be a directory")
		}
		fsys := fstest.MapFS{}
		for _, n := range []string{name1, name2} {
			fsys[n] = &fstest.MapFile{Data: data, Mode: fs.FileMode(perm) & 0o777}
		}
		if strings.ContainsRune(name1+name2, 0) {
			if err := tarfs.Write(io.Discard, fsys); !errors.Is(err, tarfs.ErrName) {
				t.Errorf("NUL name: %v", err)
			}
			return
		}
		var buf bytes.Buffer
		if err := tarfs.Write(&buf, fsys); err != nil {
			t.Fatal(err)
		}
		got := readTar(t, buf.Bytes())
		var files []string
		for name, f := range got {
			if !f.dir {
				files = append(files, name)
				if f.data != string(data) || f.mode != tarfs.FileMode(fs.FileMode(perm)) {
					t.Errorf("%s: %q %o", name, f.data, f.mode)
				}
			}
		}
		slices.Sort(files)
		want := slices.Compact(slices.Sorted(maps.Keys(fsys)))
		if !slices.Equal(files, want) {
			t.Errorf("files %q, want %q", files, want)
		}
	})
}
