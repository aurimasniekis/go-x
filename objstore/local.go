package objstore

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
)

// tmpDirName is the directory below a [Local] root that holds in-flight
// writes. Keys cannot start with it, and listings skip it.
const tmpDirName = ".objstore-tmp"

// Local is a [Store] on a directory of the local disk: the key is the
// slash-separated path below the directory. It also implements [Lister] and
// [Renamer].
//
// A put streams into a temporary file below the directory, is checked, synced
// and renamed into place, so readers never see partial content. The key space
// is the directory tree: a key cannot be both an object and the parent of
// another (putting "a/b" while "a" is an object fails), and the first key
// segment ".objstore-tmp" is reserved. Every file operation is confined to the
// directory with [os.Root]: a path that a symbolic link planted inside it (or
// restored from a backup) would lead out of the directory is refused with
// [ErrInvalidKey] and nothing outside is read, written or removed; links that
// stay inside, and are relative, still work. Writing a key whose last element
// is such a link replaces the link itself. Files are created
// 0600 and directories 0700.
//
// A Local is safe for concurrent use, including by several processes sharing
// the directory. Its methods do local file I/O and check ctx before they
// start and between chunks of a copy.
type Local struct {
	dir string
}

// NewLocal returns a store rooted at dir, creating it (and its parents) when
// missing. It returns an error when dir is empty or cannot be created as a
// directory.
func NewLocal(dir string) (*Local, error) {
	if dir == "" {
		return nil, fmt.Errorf("%w: empty directory", ErrInvalidOption)
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return nil, fmt.Errorf("objstore: %w", err)
	}
	if err := os.MkdirAll(abs, 0o700); err != nil {
		return nil, fmt.Errorf("objstore: %w", err)
	}
	return &Local{dir: abs}, nil
}

// path returns the slash-separated path of key below the store directory.
func (l *Local) path(key string) (string, error) {
	if err := checkKey(key); err != nil {
		return "", err
	}
	if first, _, _ := strings.Cut(key, "/"); first == tmpDirName {
		return "", fmt.Errorf("%w: %q is reserved", ErrInvalidKey, tmpDirName)
	}
	return filepath.FromSlash(key), nil
}

// root opens the store directory as an [os.Root]; the caller closes it. All
// file access goes through it so that no path can leave the directory.
func (l *Local) root() (*os.Root, error) {
	r, err := os.OpenRoot(l.dir)
	if err != nil {
		return nil, wrap(err)
	}
	return r, nil
}

// escapes reports whether err is os.Root refusing a path that leaves the root.
// The os package exports no sentinel for it.
func escapes(err error) bool {
	return err != nil && strings.Contains(err.Error(), "path escapes from parent")
}

// mapErr turns "no such file" outcomes into [ErrNotFound] and paths that leave
// the store directory into [ErrInvalidKey].
func mapErr(key string, err error) error {
	switch {
	case errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR):
		return notFound(key)
	case escapes(err):
		return fmt.Errorf("%w: %s: path leaves the store directory", ErrInvalidKey, key)
	}
	return err
}

// Put implements [Store].
func (l *Local) Put(ctx context.Context, key string, r io.Reader, size int64, sum string) error {
	dst, err := l.path(key)
	if err != nil {
		return err
	}
	want, err := parseSum(sum)
	if err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	if size < 0 {
		return fmt.Errorf("%w: %s: negative size %d", ErrSize, key, size)
	}
	if err := ctx.Err(); err != nil {
		return wrap(err)
	}
	root, err := l.root()
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if err := root.MkdirAll(tmpDirName, 0o700); err != nil {
		return mapErr(key, wrap(err))
	}
	f, tmp, err := createTemp(root)
	if err != nil {
		return mapErr(key, wrap(err))
	}
	defer func() { _ = root.Remove(tmp) }()
	h := sha256.New()
	n, err := copyN(ctx, io.MultiWriter(f, h), r, size+1)
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	switch {
	case err != nil:
		return fmt.Errorf("%s: %w", key, err)
	case n != size:
		return fmt.Errorf("%w: %s: read %d bytes, want %d", ErrSize, key, n, size)
	case want != nil && !bytes.Equal(h.Sum(nil), want):
		return fmt.Errorf("%w: %s", ErrChecksum, key)
	}
	return mapErr(key, wrap(place(root, tmp, dst)))
}

// placeAttempts bounds how often [place] retries a lost race with prune.
const placeAttempts = 1000

// place renames src to dst, creating the parent directories of dst first. A
// concurrent Delete or Rename may prune a parent that was just created (or
// was empty) between the MkdirAll and the rename, which surfaces as a missing
// directory or a lost mkdir race; the pair is then retried, a bounded number
// of times, so a put is never failed by another key's pruning.
func place(root *os.Root, src, dst string) error {
	dir := filepath.Dir(dst)
	var err error
	for range placeAttempts {
		if dir != "." {
			if err = root.MkdirAll(dir, 0o700); err != nil {
				if errors.Is(err, fs.ErrNotExist) || errors.Is(err, fs.ErrExist) {
					continue
				}
				return wrap(err)
			}
		}
		if err = root.Rename(src, dst); err == nil || !errors.Is(err, fs.ErrNotExist) {
			return wrap(err)
		}
	}
	return wrap(err)
}

// createTemp creates a fresh file in the reserved folder of root.
func createTemp(root *os.Root) (*os.File, string, error) {
	for range 10000 {
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			return nil, "", wrap(err)
		}
		name := filepath.Join(tmpDirName, "put-"+hex.EncodeToString(b[:]))
		f, err := root.OpenFile(name, os.O_RDWR|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue
		}
		return f, name, wrap(err)
	}
	return nil, "", fs.ErrExist
}

type localObject struct {
	*os.File
	info Info
}

// Info implements [Object].
func (o *localObject) Info() Info { return o.info }

// Open implements [Store].
func (l *Local) Open(ctx context.Context, key string) (Object, error) {
	p, err := l.path(key)
	if err != nil {
		return nil, err
	}
	if err := ctx.Err(); err != nil {
		return nil, wrap(err)
	}
	root, err := l.root()
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	f, err := root.Open(p)
	if err != nil {
		return nil, mapErr(key, err)
	}
	fi, err := f.Stat()
	if err != nil {
		_ = f.Close()
		return nil, wrap(err)
	}
	if !fi.Mode().IsRegular() {
		_ = f.Close()
		return nil, notFound(key)
	}
	return &localObject{File: f, info: infoOf(key, fi)}, nil
}

// Stat implements [Store].
func (l *Local) Stat(ctx context.Context, key string) (Info, error) {
	p, err := l.path(key)
	if err != nil {
		return Info{}, err
	}
	if err := ctx.Err(); err != nil {
		return Info{}, wrap(err)
	}
	root, err := l.root()
	if err != nil {
		return Info{}, err
	}
	defer func() { _ = root.Close() }()
	fi, err := root.Stat(p)
	if err != nil {
		return Info{}, mapErr(key, err)
	}
	if !fi.Mode().IsRegular() {
		return Info{}, notFound(key)
	}
	return infoOf(key, fi), nil
}

func infoOf(key string, fi fs.FileInfo) Info {
	return Info{Key: key, Size: fi.Size(), ModTime: fi.ModTime().UTC()}
}

// Delete implements [Store]. Directories left empty by the removal are removed
// too.
func (l *Local) Delete(ctx context.Context, key string) error {
	p, err := l.path(key)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return wrap(err)
	}
	root, err := l.root()
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if fi, err := root.Lstat(p); err == nil && fi.IsDir() {
		return nil // a folder, not an object
	}
	if err := root.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
		return mapErr(key, wrap(err))
	}
	prune(root, filepath.Dir(p))
	return nil
}

// prune removes dir and its parents while they are empty, up to the root.
func prune(root *os.Root, dir string) {
	for dir != "." && dir != string(filepath.Separator) {
		if root.Remove(dir) != nil { // fails while the directory has content
			return
		}
		dir = filepath.Dir(dir)
	}
}

// Rename implements [Renamer]: the file is renamed in place (a rename within
// one directory tree is atomic), replacing any object at to.
func (l *Local) Rename(ctx context.Context, from, to string) error {
	src, err := l.path(from)
	if err != nil {
		return err
	}
	dst, err := l.path(to)
	if err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return wrap(err)
	}
	root, err := l.root()
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	if fi, err := root.Stat(src); err != nil {
		return mapErr(from, err)
	} else if !fi.Mode().IsRegular() {
		return notFound(from)
	}
	if src == dst {
		return nil
	}
	if err := place(root, src, dst); err != nil {
		return mapErr(from, wrap(err))
	}
	prune(root, filepath.Dir(src))
	return nil
}

// List implements [Lister]. The directory below the store is walked (symbolic
// links are never followed, so objects behind them are not listed) and the
// matches are sorted by key before they are yielded, so a very large store
// costs memory proportional to the number of matches.
func (l *Local) List(ctx context.Context, prefix string) iter.Seq2[Info, error] {
	return func(yield func(Info, error) bool) {
		if err := checkPrefix(prefix); err != nil {
			yield(Info{}, err)
			return
		}
		root, err := l.root()
		if err != nil {
			yield(Info{}, err)
			return
		}
		defer func() { _ = root.Close() }()
		start := "."
		if before, _, ok := strings.CutLast(prefix, "/"); ok {
			start = before
		}
		var out []Info
		err = fs.WalkDir(root.FS(), start, func(key string, d fs.DirEntry, err error) error {
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) || escapes(err) {
					return nil // removed while listing, no such folder, or a link out of the store
				}
				return err
			}
			if cerr := ctx.Err(); cerr != nil {
				return wrap(cerr)
			}
			if d.IsDir() {
				if key == tmpDirName {
					return fs.SkipDir
				}
				return nil
			}
			if !d.Type().IsRegular() || !strings.HasPrefix(key, prefix) {
				return nil
			}
			fi, err := d.Info()
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			} else if err != nil {
				return wrap(err)
			}
			out = append(out, infoOf(key, fi))
			return nil
		})
		if err != nil {
			yield(Info{}, err)
			return
		}
		slices.SortFunc(out, func(a, b Info) int { return strings.Compare(a.Key, b.Key) })
		for _, info := range out {
			if !yield(info, nil) {
				return
			}
		}
	}
}
