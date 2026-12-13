package fsguard

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// PrepareDir creates dir with mode 0700, or verifies that an existing dir is
// private ([CheckPrivate]), then does the same for each of subdirs, which are
// relative to dir. Missing parents of dir are created too. Local file I/O
// only, so it takes no context.
//
// It returns [ErrInvalidPath] for an empty, absolute or escaping subdir, an
// error wrapping [ErrNotPrivate] for a directory with loose permissions or
// another owner (it never changes the mode of an existing directory), and a
// wrapped OS error otherwise.
func PrepareDir(dir string, subdirs ...string) error {
	for _, s := range subdirs {
		if s == "" || filepath.IsAbs(s) || !filepath.IsLocal(s) {
			return fmt.Errorf("%w: subdirectory %q", ErrInvalidPath, s)
		}
	}
	if err := ensurePrivateDir(dir); err != nil {
		return err
	}
	for _, s := range subdirs {
		if err := ensurePrivateDir(filepath.Join(dir, s)); err != nil {
			return err
		}
	}
	return nil
}

func ensurePrivateDir(dir string) error {
	fi, err := os.Stat(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if err := os.MkdirAll(dir, 0o700); err != nil {
			return fmt.Errorf("fsguard: create %s: %w", dir, err)
		}
		if fi, err = os.Stat(dir); err != nil {
			return fmt.Errorf("fsguard: stat %s: %w", dir, err)
		}
	case err != nil:
		return fmt.Errorf("fsguard: stat %s: %w", dir, err)
	}
	if !fi.IsDir() {
		return fmt.Errorf("%w: %s is not a directory", ErrInvalidPath, dir)
	}
	return checkInfo(dir, fi)
}

// CheckPrivate verifies that path (a file or directory, symlinks followed) is
// owned by the effective user and has no group or other permission bits. The
// error wraps [ErrNotPrivate] and says which rule failed and how to fix it. A
// path that cannot be stat'ed returns the wrapped OS error. Ownership is not
// checked on platforms without Unix ownership.
func CheckPrivate(path string) error {
	fi, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("fsguard: stat %s: %w", path, err)
	}
	return checkInfo(path, fi)
}

func checkInfo(path string, fi os.FileInfo) error {
	if perm := fi.Mode().Perm(); perm&0o077 != 0 {
		return fmt.Errorf("%w: %s has mode %04o and must not be accessible by group or others (chmod 0700 for directories, 0600 for files)", ErrNotPrivate, path, perm)
	}
	if uid, foreign := foreignOwner(fi); foreign {
		return fmt.Errorf("%w: %s is owned by uid %d, not the current user (uid %d)", ErrNotPrivate, path, uid, os.Geteuid())
	}
	return nil
}
