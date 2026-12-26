package storage

import (
	"cmp"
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
//
// By default a cleanup removes every old file, even when that empties the
// directory, for example of all backups when no new one was made for a while.
// [FileSource.KeepNewest] protects the newest ones.
type FileSource struct {
	dir, suffix string
	keep        int
}

// Files returns a source over the files whose names end in suffix, such as
// ".log", in dir. dir is relative to the directory given to [New] and must
// stay inside it; "." is that directory itself. [New] refuses an empty
// suffix and one with a path separator. A directory that does not exist
// holds nothing.
func Files(dir, suffix string) FileSource { return FileSource{dir: dir, suffix: suffix} }

// KeepNewest returns a copy of f whose cleanups never remove the n newest
// files, however old they are. The default, 0, keeps none; [New] refuses a
// negative n with an error wrapping [ErrInvalidOption].
//
// The newest n are picked from all the files of the source, so a file newer
// than the cutoff counts towards n: with n of 1 and one recent file, every old
// file is removed. Newest means the latest modification time; of files with
// the same time, the name that sorts last (byte by byte) is the newer one.
// Contents are not checked, so an empty or broken file counts like any other.
//
// A preview and the cleanup confirming it remove the same files while the
// directory does not change. The newest n are picked again on each call: after
// a newer file arrives, the confirmation can also remove an old file that the
// preview kept, and after a kept file is removed, it keeps the next one.
func (f FileSource) KeepNewest(n int) FileSource {
	f.keep = n
	return f
}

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
	// keep is how many of the newest files a cleanup leaves alone.
	keep int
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
	case f.keep < 0:
		return nil, invalid("a file source cannot keep %d files", f.keep)
	}
	b := &boundFiles{base: base, dir: filepath.Clean(f.dir), suffix: f.suffix, keep: f.keep, remove: (*os.Root).Remove}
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
	err := b.walk(ctx, 0, func(_ *os.Root, info fs.FileInfo) error {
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
	err := b.walk(ctx, b.keep, func(root *os.Root, info fs.FileInfo) error {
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

// walk calls fn, in name order, for every file of the source except the keep
// newest.
func (b *boundFiles) walk(ctx context.Context, keep int, fn func(root *os.Root, info fs.FileInfo) error) (err error) {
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
	if keep > 0 {
		kept, err := b.newest(ctx, root, names, database, keep)
		if err != nil {
			return err
		}
		names = slices.DeleteFunc(names, func(n string) bool { return kept[n] })
	}
	return b.each(ctx, root, names, database, func(info fs.FileInfo) error { return fn(root, info) })
}

// each calls fn for every name that is a file of the source.
func (b *boundFiles) each(ctx context.Context, root *os.Root, names []string, database []fs.FileInfo,
	fn func(info fs.FileInfo) error,
) error {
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
		if err := fn(info); err != nil {
			return err
		}
	}
	return nil
}

// newest returns the names of the n newest files of the source; of files with
// the same modification time, the greater name is the newer one.
func (b *boundFiles) newest(ctx context.Context, root *os.Root, names []string, database []fs.FileInfo, n int,
) (map[string]bool, error) {
	var files []fs.FileInfo
	err := b.each(ctx, root, names, database, func(info fs.FileInfo) error {
		files = append(files, info)
		return nil
	})
	if err != nil {
		return nil, err
	}
	slices.SortFunc(files, func(x, y fs.FileInfo) int {
		return cmp.Or(y.ModTime().Compare(x.ModTime()), strings.Compare(y.Name(), x.Name()))
	})
	kept := make(map[string]bool)
	for _, f := range files[:min(n, len(files))] {
		kept[f.Name()] = true
	}
	return kept, nil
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
