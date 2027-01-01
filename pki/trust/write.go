package trust

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
)

// Write writes p.Files into dir. Writing is local file I/O, so it takes no
// context.
//
// Missing directories are created with mode 0755, whatever the umask. The mode
// of a directory that exists is not changed: if dir is not readable and
// searchable for everybody, Write returns an error. Each file gets the
// permissions of File.Mode plus read for everybody, without write for group and
// others, whatever the umask.
//
// Each file is replaced atomically: it is written under a temporary name in dir,
// synced, and renamed over the old one, so a reader sees the old content or the
// new, never a part. A link at that name is replaced, not followed. The set of
// files is not replaced as a whole: all are written before the first is renamed,
// but a reader in between, or a failed rename, can leave old and new files side
// by side. Files of earlier plans that p does not hold stay.
//
// It returns, before anything is written, [ErrInvalidInput] for a plan without
// files, with a bad file name or a dir that others cannot read, [ErrConflict]
// for two different files of one name and [ErrPrivateKey] for a file that holds
// a private key in PEM form. It also returns errors of the file system.
func (p Plan) Write(dir string) (err error) {
	if len(p.Files) == 0 {
		return fmt.Errorf("%w: plan has no files", ErrInvalidInput)
	}
	if dir == "" {
		return fmt.Errorf("%w: no directory", ErrInvalidInput)
	}
	checked := map[string]File{}
	for _, f := range p.Files {
		if err := addFile(checked, f); err != nil {
			return err
		}
	}
	dir = filepath.Clean(dir)
	if err := makeDir(dir); err != nil {
		return fmt.Errorf("trust: create directory: %w", err)
	}
	if err := checkReadable(dir); err != nil {
		return err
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

// makeDir creates dir and what is missing above it, and sets the mode of the
// directories it creates itself. Its errors are those of the os package, which
// name the operation and the path.
//
//nolint:wrapcheck // Write wraps them
func makeDir(dir string) error {
	info, err := os.Stat(dir)
	switch {
	case err == nil:
		if !info.IsDir() {
			return &fs.PathError{Op: "mkdir", Path: dir, Err: syscall.ENOTDIR}
		}
		return nil
	case !errors.Is(err, fs.ErrNotExist):
		return err
	}
	if parent := filepath.Dir(dir); parent != dir {
		if err := makeDir(parent); err != nil {
			return err
		}
	}
	if err := os.Mkdir(dir, 0o755); err != nil { //nolint:gosec // public certificates
		if errors.Is(err, fs.ErrExist) { // made by somebody else: theirs to set
			return nil
		}
		return err
	}
	return os.Chmod(dir, 0o755) //nolint:gosec // public certificates
}

// checkReadable checks that everybody can read and search dir.
func checkReadable(dir string) error {
	info, err := os.Stat(dir)
	if err != nil {
		return fmt.Errorf("trust: check directory: %w", err)
	}
	if runtime.GOOS != "windows" && info.Mode()&0o555 != 0o555 {
		return fmt.Errorf("%w: directory %s has mode %o: not readable and searchable for everybody", ErrInvalidInput, strconv.Quote(dir), info.Mode().Perm())
	}
	return nil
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
