package objstore

import (
	"bytes"
	"context"
	"crypto/sha256"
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
// segment ".objstore-tmp" is reserved. Symbolic links inside the directory
// are followed, so keep the tree free of untrusted ones. Files are created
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

// path returns the file that holds key.
func (l *Local) path(key string) (string, error) {
	if err := checkKey(key); err != nil {
		return "", err
	}
	if first, _, _ := strings.Cut(key, "/"); first == tmpDirName {
		return "", fmt.Errorf("%w: %q is reserved", ErrInvalidKey, tmpDirName)
	}
	return filepath.Join(l.dir, filepath.FromSlash(key)), nil
}

// mapErr turns "no such file" outcomes into [ErrNotFound].
func mapErr(key string, err error) error {
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return notFound(key)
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
	tmpDir := filepath.Join(l.dir, tmpDirName)
	if err := os.MkdirAll(tmpDir, 0o700); err != nil {
		return wrap(err)
	}
	f, err := os.CreateTemp(tmpDir, "put-*")
	if err != nil {
		return wrap(err)
	}
	tmp := f.Name()
	defer func() { _ = os.Remove(tmp) }()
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
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return wrap(err)
	}
	return wrap(os.Rename(tmp, dst))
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
	f, err := os.Open(p)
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
	fi, err := os.Stat(p)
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
	if fi, err := os.Lstat(p); err == nil && fi.IsDir() {
		return nil // a folder, not an object
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, syscall.ENOTDIR) {
		return wrap(err)
	}
	l.prune(filepath.Dir(p))
	return nil
}

// prune removes dir and its parents while they are empty, up to the store
// directory.
func (l *Local) prune(dir string) {
	for dir != l.dir && strings.HasPrefix(dir, l.dir+string(filepath.Separator)) {
		if os.Remove(dir) != nil { // fails while the directory has content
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
	if fi, err := os.Stat(src); err != nil {
		return mapErr(from, err)
	} else if !fi.Mode().IsRegular() {
		return notFound(from)
	}
	if src == dst {
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o700); err != nil {
		return wrap(err)
	}
	if err := os.Rename(src, dst); err != nil {
		return mapErr(from, err)
	}
	l.prune(filepath.Dir(src))
	return nil
}

// List implements [Lister]. The directory below the store is walked and the
// matches are sorted by key before they are yielded, so a very large store
// costs memory proportional to the number of matches.
func (l *Local) List(ctx context.Context, prefix string) iter.Seq2[Info, error] {
	return func(yield func(Info, error) bool) {
		if err := checkPrefix(prefix); err != nil {
			yield(Info{}, err)
			return
		}
		walkRoot := filepath.Join(l.dir, filepath.FromSlash(prefix[:strings.LastIndexByte(prefix, '/')+1]))
		var out []Info
		err := filepath.WalkDir(walkRoot, func(p string, d fs.DirEntry, err error) error {
			if err != nil {
				if errors.Is(err, fs.ErrNotExist) {
					return nil // removed while listing, or no such folder
				}
				return err
			}
			if cerr := ctx.Err(); cerr != nil {
				return wrap(cerr)
			}
			rel, err := filepath.Rel(l.dir, p)
			if err != nil {
				return wrap(err)
			}
			key := filepath.ToSlash(rel)
			if d.IsDir() {
				if key == tmpDirName {
					return filepath.SkipDir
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
