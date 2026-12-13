// Package tarfs walks an [fs.FS] for copying it to a target, and writes
// it as a tar stream.
package tarfs

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"strings"
	"time"
)

// Errors for entries that cannot be copied.
var (
	ErrType = errors.New("not a regular file or directory")
	ErrName = errors.New("invalid name")
)

// Entry is a file or directory below the root of an fs.FS.
type Entry struct {
	Name string      // slash-separated path relative to the root; never "."
	Dir  bool        // a directory, else a regular file
	Mode fs.FileMode // permission bits to create it with
	Size int64       // size of a regular file
}

// DirMode returns the permissions to create a directory with: those of m
// if they give the owner read, write and search permission, else 0700. The
// copy must stay writable by its owner so it can be filled and removed.
func DirMode(m fs.FileMode) fs.FileMode {
	if p := m.Perm(); p&0o700 == 0o700 {
		return p
	}
	return 0o700
}

// FileMode returns the permissions to create a regular file with: those
// of m, or 0600 when m has none (as in an fstest.MapFS entry without a
// Mode).
func FileMode(m fs.FileMode) fs.FileMode {
	if p := m.Perm(); p != 0 {
		return p
	}
	return 0o600
}

// RootMode returns the permissions for the root directory of fsys.
func RootMode(fsys fs.FS) (fs.FileMode, error) {
	fi, err := fs.Stat(fsys, ".")
	if err != nil {
		return 0, fmt.Errorf("stat root: %w", err)
	}
	if !fi.IsDir() {
		return 0, fmt.Errorf("root: %w", ErrType)
	}
	return DirMode(fi.Mode()), nil
}

// Walk calls fn for every entry below the root of fsys, parents before
// children, in lexical order. It fails with an error wrapping [ErrType]
// for anything that is not a regular file or a directory, such as a
// symbolic link, and with [ErrName] for a name that is not a valid relative path (NUL, "..",
// an empty element, a slash inside one entry name), which a hostile fs.FS
// can produce.
func Walk(fsys fs.FS, fn func(Entry) error) error {
	err := fs.WalkDir(fsys, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if name == "." {
			return nil
		}
		if strings.IndexByte(name, 0) >= 0 || !fs.ValidPath(name) || strings.Contains(d.Name(), "/") {
			return fmt.Errorf("%q: %w", name, ErrName)
		}
		info, err := d.Info()
		if err != nil {
			return err //nolint:wrapcheck // WalkDir callers get the fs error as is
		}
		e := Entry{Name: name}
		switch {
		case info.IsDir():
			e.Dir, e.Mode = true, DirMode(info.Mode())
		case info.Mode().IsRegular():
			e.Mode, e.Size = FileMode(info.Mode()), info.Size()
		default:
			return fmt.Errorf("%s: %w", name, ErrType)
		}
		return fn(e)
	})
	if err != nil {
		return fmt.Errorf("walk: %w", err)
	}
	return nil
}

// Write writes fsys to w as a tar stream with the entries Walk visits.
// Owners are left empty and times are the Unix epoch: the extracting side
// chooses both.
func Write(w io.Writer, fsys fs.FS) error {
	tw := tar.NewWriter(w)
	err := Walk(fsys, func(e Entry) error {
		hdr := &tar.Header{
			Name:    e.Name,
			Mode:    int64(e.Mode),
			ModTime: time.Unix(0, 0),
		}
		if e.Dir {
			hdr.Typeflag, hdr.Name = tar.TypeDir, e.Name+"/"
			if err := tw.WriteHeader(hdr); err != nil {
				return fmt.Errorf("%s: %w", e.Name, err)
			}
			return nil
		}
		hdr.Typeflag, hdr.Size = tar.TypeReg, e.Size
		if err := tw.WriteHeader(hdr); err != nil {
			return fmt.Errorf("%s: %w", e.Name, err)
		}
		return copyFile(tw, fsys, e.Name)
	})
	if err != nil {
		return err
	}
	if err := tw.Close(); err != nil {
		return fmt.Errorf("finish tar: %w", err)
	}
	return nil
}

// copyFile copies the file name from fsys to w.
func copyFile(w io.Writer, fsys fs.FS, name string) error {
	f, err := fsys.Open(name)
	if err != nil {
		return err //nolint:wrapcheck // returned through Walk, which adds context
	}
	defer func() { _ = f.Close() }()
	if _, err := io.Copy(w, f); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}
