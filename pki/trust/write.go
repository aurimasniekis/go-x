package trust

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"syscall"
)

// Write writes p.Files into dir. Writing is local file I/O, so it takes no
// context.
//
// Missing directories are created with mode 0755, and dir is made readable and
// searchable for everybody. Each file gets the permissions of File.Mode plus
// read for everybody, without write for group and others, whatever the umask.
//
// Each file is replaced atomically: it is written under a temporary name in dir,
// synced, and renamed over the old one, so a reader sees the old content or the
// new, never a part. A link at that name is replaced, not followed. The set of
// files is not replaced as a whole: all are written before the first is renamed,
// but a reader in between, or a failed rename, can leave old and new files side
// by side. Files of earlier plans that p does not hold stay.
//
// It returns [ErrInvalidInput] for a plan without files or with a bad file name,
// and errors of the file system.
func (p Plan) Write(dir string) (err error) {
	if len(p.Files) == 0 {
		return fmt.Errorf("%w: plan has no files", ErrInvalidInput)
	}
	if dir == "" {
		return fmt.Errorf("%w: no directory", ErrInvalidInput)
	}
	for _, f := range p.Files {
		if err := checkFileName(f.Name); err != nil {
			return err
		}
	}
	if err := makeDir(filepath.Clean(dir)); err != nil {
		return fmt.Errorf("trust: create directory: %w", err)
	}

	temps := make([]string, 0, len(p.Files))
	defer func() {
		for _, t := range temps {
			if rmErr := os.Remove(t); rmErr != nil && !errors.Is(rmErr, fs.ErrNotExist) {
				err = errors.Join(err, fmt.Errorf("trust: remove temporary file: %w", rmErr))
			}
		}
	}()
	for _, f := range p.Files {
		temp, err := writeTemp(dir, f)
		if temp != "" {
			temps = append(temps, temp)
		}
		if err != nil {
			return fmt.Errorf("trust: write %s: %w", f.Name, err)
		}
	}
	for i, f := range p.Files {
		if err := os.Rename(temps[i], filepath.Join(dir, f.Name)); err != nil {
			return fmt.Errorf("trust: write %s: %w", f.Name, err)
		}
	}
	if err := syncDir(dir); err != nil {
		return fmt.Errorf("trust: sync directory: %w", err)
	}
	return nil
}

// makeDir creates dir and what is missing above it, and makes the directories
// it creates, and dir itself, usable by everybody. Its errors are those of the
// os package, which name the operation and the path.
//
//nolint:wrapcheck // Write wraps them
func makeDir(dir string) error {
	info, err := os.Stat(dir)
	switch {
	case err == nil:
		if !info.IsDir() {
			return &fs.PathError{Op: "mkdir", Path: dir, Err: syscall.ENOTDIR}
		}
		if info.Mode()&0o555 == 0o555 {
			return nil
		}
		return os.Chmod(dir, info.Mode()|0o555)
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	if parent := filepath.Dir(dir); parent != dir {
		if _, err := os.Stat(parent); errors.Is(err, fs.ErrNotExist) {
			if err := makeDir(parent); err != nil {
				return err
			}
		}
	}
	if err := os.Mkdir(dir, 0o755); err != nil && !errors.Is(err, fs.ErrExist) { //nolint:gosec // public certificates
		return err
	}
	return os.Chmod(dir, 0o755) //nolint:gosec // public certificates
}

// writeTemp writes f under a temporary name in dir and returns that name, also
// when it fails after creating the file.
//
//nolint:wrapcheck // Write wraps them
func writeTemp(dir string, f File) (name string, err error) {
	t, err := os.CreateTemp(dir, ".trust-*.tmp")
	if err != nil {
		return "", err
	}
	defer func() { err = errors.Join(err, t.Close()) }()
	if _, err := t.Write(f.Data); err != nil {
		return t.Name(), err
	}
	if err := t.Chmod(f.Mode.Perm()&^0o022 | 0o444); err != nil {
		return t.Name(), err
	}
	return t.Name(), t.Sync()
}

//nolint:wrapcheck // Write wraps them
func syncDir(dir string) (err error) {
	if runtime.GOOS == "windows" { // directories cannot be synced there
		return nil
	}
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, d.Close()) }()
	return d.Sync()
}
