package hostexec_test

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"testing/fstest"
	"time"

	"github.com/aurimasniekis/go-x/hostexec"
)

// hostileFS lists entries that no honest fs.FS has: names that climb out of
// the directory or hold a slash.
type hostileFS struct {
	fstest.MapFS
	names []string
}

func (h hostileFS) ReadDir(name string) ([]fs.DirEntry, error) {
	if name != "." {
		return h.MapFS.ReadDir(name)
	}
	var out []fs.DirEntry
	for _, n := range h.names {
		out = append(out, fs.FileInfoToDirEntry(hostileInfo(n)))
	}
	return out, nil
}

// Open serves the hostile names, so that only a name check stops them.
func (h hostileFS) Open(name string) (fs.File, error) {
	if slices.Contains(h.names, name) {
		return h.MapFS.Open("ok")
	}
	return h.MapFS.Open(name)
}

type hostileInfo string

func (n hostileInfo) Name() string     { return string(n) }
func (hostileInfo) Size() int64        { return 1 }
func (hostileInfo) Mode() fs.FileMode  { return 0o644 }
func (hostileInfo) ModTime() time.Time { return time.Time{} }
func (hostileInfo) IsDir() bool        { return false }
func (hostileInfo) Sys() any           { return nil }

// testWriteFSHostileNames checks that WriteFS refuses entry names that
// would land outside the new directory, and writes nothing there.
func testWriteFSHostileNames(t caseT, w *world, h *hostexec.Host) {
	for _, name := range []string{"../evil", "a/../../evil", "/abs"} {
		dir := filepath.Join(w.dir, "tree")
		fsys := hostileFS{MapFS: fstest.MapFS{"ok": {}}, names: []string{name}}
		if err := h.WriteFS(t.Context(), dir, fsys); err == nil {
			t.Errorf("%q: WriteFS succeeded", name)
		}
		for _, p := range []string{filepath.Join(w.dir, "evil"), filepath.Join(w.dir, "abs"), dir} {
			if _, err := os.Lstat(p); err == nil {
				t.Errorf("%q: %s exists", name, p)
			}
		}
	}
}
