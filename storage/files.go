package storage

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/sqlitedb"
)

// FileSource is a [Source] over the files of one directory; create it with
// [Files]. Use it as the Source of a [Category]: [New] binds it to its
// directory, and its methods return an error wrapping [ErrInvalidOption]
// until then.
//
// Only regular files with the suffix directly in the directory count: links,
// subdirectories and other files are neither reported nor removed. A file is
// aged by its modification time. All access goes through [os.Root], so a
// directory that links outside New's directory is refused. The files of the
// database given to New are never counted or removed.
//
// Cleanup removes one file at a time and stops at the first failure; its
// Result counts the files removed before it. A file that is gone by then is
// neither an error nor counted.
type FileSource struct {
	dir, suffix string
}

// Files returns a source over the files whose names end in suffix, such as
// ".log", in dir. dir is relative to the directory given to [New] and must
// stay inside it; "." is that directory itself. [New] refuses an empty
// suffix and one with a path separator. A directory that does not exist
// holds nothing.
func Files(dir, suffix string) FileSource { return FileSource{dir: dir, suffix: suffix} }

// Usage returns an error wrapping [ErrInvalidOption]: a FileSource works
// once [New] has bound it.
func (FileSource) Usage(context.Context) (Usage, error) { return Usage{}, unbound() }

// Cleanup returns an error wrapping [ErrInvalidOption]: a FileSource works
// once [New] has bound it.
func (FileSource) Cleanup(context.Context, time.Time, bool) (Result, error) {
	return Result{}, unbound()
}

type boundFiles struct {
	base, dir, suffix string
	// database lists the database's files, which are left alone.
	database []string
	remove   func(root *os.Root, name string) error
}

func bindFiles(db *sqlitedb.DB, base string, f FileSource) (*boundFiles, error) {
	switch {
	case base == "":
		return nil, invalid("a file source needs a directory")
	case !filepath.IsLocal(f.dir):
		return nil, invalid("file directory %q is not a path inside the storage directory", f.dir)
	case f.suffix == "" || strings.ContainsAny(f.suffix, `/\`):
		return nil, invalid("file suffix %q is empty or has a path separator", f.suffix)
	}
	b := &boundFiles{base: base, dir: filepath.Clean(f.dir), suffix: f.suffix, remove: (*os.Root).Remove}
	if db != nil {
		for _, s := range []string{"", "-wal", "-shm", "-journal", ".lock"} {
			b.database = append(b.database, db.Path()+s)
		}
	}
	return b, nil
}

// Usage implements [Source].
func (b *boundFiles) Usage(ctx context.Context) (Usage, error) {
	var u Usage
	err := b.walk(ctx, func(_ *os.Root, info fs.FileInfo) error {
		u.Count++
		u.Bytes += info.Size()
		if at := info.ModTime().UTC(); u.Oldest.IsZero() || at.Before(u.Oldest) {
			u.Oldest = at
		}
		return nil
	})
	if err != nil {
		return Usage{}, err
	}
	return u, nil
}

// Cleanup implements [Source].
func (b *boundFiles) Cleanup(ctx context.Context, before time.Time, dryRun bool) (Result, error) {
	res := Result{Before: before, DryRun: dryRun}
	err := b.walk(ctx, func(root *os.Root, info fs.FileInfo) error {
		if !info.ModTime().Before(before) {
			return nil
		}
		if !dryRun {
			switch err := b.remove(root, info.Name()); {
			case errors.Is(err, fs.ErrNotExist):
				return nil
			case err != nil:
				return fmt.Errorf("storage: remove file: %w", err)
			}
		}
		res.Count++
		res.Bytes += info.Size()
		return nil
	})
	return res, err
}

// walk calls fn, in name order, for every file of the source.
func (b *boundFiles) walk(ctx context.Context, fn func(root *os.Root, info fs.FileInfo) error) (err error) {
	base, err := os.OpenRoot(b.base)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("storage: open directory: %w", err)
	}
	defer func() { _ = base.Close() }()
	root, err := base.OpenRoot(b.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("storage: open directory %s: %w", b.dir, err)
	}
	defer func() { _ = root.Close() }()
	names, err := b.names(root)
	if err != nil {
		return fmt.Errorf("storage: read directory %s: %w", b.dir, err)
	}
	database := b.databaseFiles()
	for _, name := range names {
		if err := ctx.Err(); err != nil {
			return fmt.Errorf("storage: read directory %s: %w", b.dir, err)
		}
		info, err := root.Lstat(name)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("storage: %w", err)
		}
		isDatabase := slices.ContainsFunc(database, func(d fs.FileInfo) bool { return os.SameFile(d, info) })
		if !info.Mode().IsRegular() || isDatabase {
			continue
		}
		if err := fn(root, info); err != nil {
			return err
		}
	}
	return nil
}

// names returns the sorted names in root that end in the suffix.
func (b *boundFiles) names(root *os.Root) ([]string, error) {
	d, err := root.Open(".")
	if err != nil {
		return nil, fmt.Errorf("open: %w", err)
	}
	defer func() { _ = d.Close() }()
	all, err := d.Readdirnames(-1)
	if err != nil {
		return nil, fmt.Errorf("list: %w", err)
	}
	names := slices.DeleteFunc(all, func(n string) bool { return !strings.HasSuffix(n, b.suffix) })
	slices.Sort(names)
	return names, nil
}

func (b *boundFiles) databaseFiles() []fs.FileInfo {
	var out []fs.FileInfo
	for _, p := range b.database {
		if info, err := os.Stat(p); err == nil {
			out = append(out, info)
		}
	}
	return out
}
