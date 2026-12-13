package settings

import (
	"fmt"
	"io"
	"io/fs"
	"iter"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/claude/settings/internal/jsonobj"
)

// ApplyMode says how [Apply] writes a file into a directory that may
// already hold one.
type ApplyMode uint8

const (
	// ApplyReplace writes the file whole. It is the zero value. Apply
	// records the file as its own and removes it once a later tree no
	// longer has it.
	ApplyReplace ApplyMode = iota
	// ApplyMergeObject deep-merges the file's JSON object into the
	// existing one, creating it if missing; every key already there
	// survives unless the file sets it. Used for .claude.json. Apply never
	// removes these files or their keys.
	ApplyMergeObject
	// ApplyOwnKeys sets the file's top-level keys in the existing JSON
	// object, removes keys an earlier Apply set that the file no longer
	// has, and keeps every other key. Used for settings.json, which
	// Claude Code also writes. When a later tree writes the same path
	// with another mode, the keys it owned are not dropped from the new
	// content.
	ApplyOwnKeys
)

// String returns "replace", "merge-object" or "own-keys".
func (m ApplyMode) String() string {
	switch m {
	case ApplyReplace:
		return "replace"
	case ApplyMergeObject:
		return "merge-object"
	case ApplyOwnKeys:
		return "own-keys"
	}
	return fmt.Sprintf("ApplyMode(%d)", uint8(m))
}

// File is one file of a [Tree].
type File struct {
	// Data is the content. For ApplyMergeObject and ApplyOwnKeys it must
	// be a JSON object.
	Data []byte
	// Mode holds the permission bits; zero means 0o600.
	Mode fs.FileMode
	// Apply says how Apply writes the file.
	Apply ApplyMode
}

// defaultManifest is where Apply records ownership in a config tree.
const defaultManifest = "launch/manifest.json"

// projectManifest is where Apply records ownership in a project tree.
const projectManifest = ".claude/launch/manifest.json"

// Tree is an immutable set of files keyed by clean relative slash paths,
// such as "settings.json" or "skills/deploy/SKILL.md". Directories are
// implied by the paths.
//
// Tree implements fs.FS, fs.ReadFileFS, fs.ReadDirFS and fs.StatFS, with
// file modes, so it can be inspected with the io/fs functions, copied
// with os.CopyFS or hostexec's Host.WriteFS, or streamed into a container
// with tar.Writer.AddFS. Apply writes it into an existing directory.
//
// A Tree is safe for concurrent use. The zero Tree is empty.
type Tree struct {
	files    map[string]File
	paths    []string // sorted
	manifest string
}

// NewTree returns a Tree holding a copy of files. A zero Mode becomes
// 0o600. Apply records ownership in "launch/manifest.json", so that path
// is reserved.
//
// It returns an error wrapping [ErrPath] for a path that is not clean,
// relative and inside the tree, that is reserved, or that is both a file
// and a parent directory of another file; [ErrNotObject] for an
// ApplyMergeObject or ApplyOwnKeys file that is not a JSON object; and
// [ErrInvalid] for a Mode with bits other than permissions or an unknown
// ApplyMode.
func NewTree(files map[string]File) (*Tree, error) {
	return newTree(files, defaultManifest)
}

// newTree implements NewTree with the given manifest path.
func newTree(files map[string]File, manifest string) (*Tree, error) {
	t := &Tree{files: make(map[string]File, len(files)), manifest: manifest}
	for _, p := range sortedKeys(files) {
		f := files[p]
		switch {
		case !validRelPath(p):
			return nil, fmt.Errorf("%w: %q is not a clean relative path", ErrPath, p)
		case p == manifest:
			return nil, fmt.Errorf("%w: %q is reserved for the ownership manifest", ErrPath, p)
		case f.Mode&^fs.ModePerm != 0:
			return nil, fmt.Errorf("%w: %s: mode %v has bits other than permissions", ErrInvalid, p, f.Mode)
		case f.Apply > ApplyOwnKeys:
			return nil, fmt.Errorf("%w: %s: unknown apply mode %d", ErrInvalid, p, f.Apply)
		}
		if f.Apply != ApplyReplace {
			if _, err := jsonobj.Object(f.Data); err != nil {
				return nil, fmt.Errorf("%w: %s (%s): %w", ErrNotObject, p, f.Apply, err)
			}
		}
		if f.Mode == 0 {
			f.Mode = 0o600
		}
		f.Data = slices.Clone(f.Data)
		t.files[p] = f
		t.paths = append(t.paths, p)
	}
	for _, p := range t.paths {
		for dir := path.Dir(p); dir != "."; dir = path.Dir(dir) {
			if _, clash := t.files[dir]; clash {
				return nil, fmt.Errorf("%w: %q is a file and the parent of %q", ErrPath, dir, p)
			}
		}
	}
	return t, nil
}

// All yields every file, sorted by path. Each File holds its own copy of
// the data.
func (t *Tree) All() iter.Seq2[string, File] {
	return func(yield func(string, File) bool) {
		if t == nil {
			return
		}
		for _, p := range t.paths {
			f := t.files[p]
			f.Data = slices.Clone(f.Data)
			if !yield(p, f) {
				return
			}
		}
	}
}

// Len returns the number of files.
func (t *Tree) Len() int {
	if t == nil {
		return 0
	}
	return len(t.paths)
}

// Open opens the named file or directory. It implements fs.FS.
func (t *Tree) Open(name string) (fs.File, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrInvalid}
	}
	if f, ok := t.file(name); ok {
		return &openFile{info: fileInfo{name: path.Base(name), size: int64(len(f.Data)), mode: f.Mode}, r: strings.NewReader(string(f.Data))}, nil
	}
	entries, ok := t.dir(name)
	if !ok {
		return nil, &fs.PathError{Op: "open", Path: name, Err: fs.ErrNotExist}
	}
	return &openDir{info: dirInfo(name), entries: entries}, nil
}

// ReadFile returns a copy of the named file's content. It implements
// fs.ReadFileFS.
func (t *Tree) ReadFile(name string) ([]byte, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrInvalid}
	}
	f, ok := t.file(name)
	if !ok {
		if _, isDir := t.dir(name); isDir {
			return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrInvalid}
		}
		return nil, &fs.PathError{Op: "read", Path: name, Err: fs.ErrNotExist}
	}
	return slices.Clone(f.Data), nil
}

// ReadDir returns the entries of the named directory, sorted by name. It
// implements fs.ReadDirFS.
func (t *Tree) ReadDir(name string) ([]fs.DirEntry, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrInvalid}
	}
	entries, ok := t.dir(name)
	if !ok {
		return nil, &fs.PathError{Op: "readdir", Path: name, Err: fs.ErrNotExist}
	}
	return entries, nil
}

// Stat describes the named file or directory. It implements fs.StatFS.
func (t *Tree) Stat(name string) (fs.FileInfo, error) {
	if !fs.ValidPath(name) {
		return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrInvalid}
	}
	if f, ok := t.file(name); ok {
		return fileInfo{name: path.Base(name), size: int64(len(f.Data)), mode: f.Mode}, nil
	}
	if _, ok := t.dir(name); ok {
		return dirInfo(name), nil
	}
	return nil, &fs.PathError{Op: "stat", Path: name, Err: fs.ErrNotExist}
}

// file returns the named file.
func (t *Tree) file(name string) (File, bool) {
	if t == nil {
		return File{}, false
	}
	f, ok := t.files[name]
	return f, ok
}

// dir returns the entries of the named directory, and whether it exists.
// The root "." always exists.
func (t *Tree) dir(name string) ([]fs.DirEntry, bool) {
	prefix := name + "/"
	if name == "." {
		prefix = ""
	}
	var entries []fs.DirEntry
	seen := map[string]bool{}
	found := name == "."
	var paths []string
	if t != nil {
		paths = t.paths
	}
	for _, p := range paths {
		rest, ok := strings.CutPrefix(p, prefix)
		if !ok {
			continue
		}
		found = true
		child, _, isDir := strings.Cut(rest, "/")
		if seen[child] {
			continue
		}
		seen[child] = true
		if isDir {
			entries = append(entries, fs.FileInfoToDirEntry(dirInfo(child)))
			continue
		}
		f := t.files[p]
		entries = append(entries, fs.FileInfoToDirEntry(fileInfo{name: child, size: int64(len(f.Data)), mode: f.Mode}))
	}
	slices.SortFunc(entries, func(a, b fs.DirEntry) int { return strings.Compare(a.Name(), b.Name()) })
	return entries, found
}

// fileInfo describes a file or directory of a Tree.
type fileInfo struct {
	name string
	size int64
	mode fs.FileMode
}

// Name returns the base name.
func (i fileInfo) Name() string { return i.name }

// Size returns the length in bytes; zero for directories.
func (i fileInfo) Size() int64 { return i.size }

// Mode returns the file mode.
func (i fileInfo) Mode() fs.FileMode { return i.mode }

// ModTime returns the zero time: trees have no modification times.
func (i fileInfo) ModTime() time.Time { return time.Time{} }

// IsDir reports whether the entry is a directory.
func (i fileInfo) IsDir() bool { return i.mode.IsDir() }

// Sys returns nil.
func (i fileInfo) Sys() any { return nil }

// dirInfo describes the directory name.
func dirInfo(name string) fileInfo {
	return fileInfo{name: path.Base(name), mode: fs.ModeDir | 0o700}
}

// openFile is an open regular file of a Tree.
type openFile struct {
	info fileInfo
	r    *strings.Reader
}

// Stat describes the file.
func (f *openFile) Stat() (fs.FileInfo, error) { return f.info, nil }

// Read implements io.Reader.
func (f *openFile) Read(b []byte) (int, error) {
	return f.r.Read(b) //nolint:wrapcheck // io.Reader callers compare with io.EOF
}

// Close does nothing.
func (f *openFile) Close() error { return nil }

// Seek implements io.Seeker.
func (f *openFile) Seek(offset int64, whence int) (int64, error) {
	return f.r.Seek(offset, whence) //nolint:wrapcheck // io.Seeker errors pass through unchanged
}

// ReadAt implements io.ReaderAt.
func (f *openFile) ReadAt(b []byte, off int64) (int, error) {
	return f.r.ReadAt(b, off) //nolint:wrapcheck // io.ReaderAt callers compare with io.EOF
}

// openDir is an open directory of a Tree.
type openDir struct {
	info    fileInfo
	entries []fs.DirEntry
	offset  int
}

// Stat describes the directory.
func (d *openDir) Stat() (fs.FileInfo, error) { return d.info, nil }

// Close does nothing.
func (d *openDir) Close() error { return nil }

// Read fails: directories cannot be read as bytes.
func (d *openDir) Read([]byte) (int, error) {
	return 0, &fs.PathError{Op: "read", Path: d.info.name, Err: fs.ErrInvalid}
}

// ReadDir implements fs.ReadDirFile.
func (d *openDir) ReadDir(n int) ([]fs.DirEntry, error) {
	rest := d.entries[d.offset:]
	if n <= 0 {
		d.offset = len(d.entries)
		return slices.Clone(rest), nil
	}
	if len(rest) == 0 {
		return nil, io.EOF
	}
	n = min(n, len(rest))
	d.offset += n
	return slices.Clone(rest[:n]), nil
}
