package fsguard

import (
	"fmt"
	"os"
	"path/filepath"
)

// FsyncDir fsyncs the directory dir so that entries created, renamed or
// removed in it survive a crash. Local file I/O only, so it takes no context.
// It returns the wrapped OS error when dir cannot be opened or synced
// (some platforms cannot sync directories at all).
func FsyncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("fsguard: open dir %s: %w", dir, err)
	}
	defer d.Close() //nolint:errcheck // read-only handle
	if err := d.Sync(); err != nil {
		return fmt.Errorf("fsguard: fsync dir %s: %w", dir, err)
	}
	return nil
}

// WriteFileSync atomically replaces the file at path with data and perm: it
// writes a temporary file in the same directory, syncs it, renames it over
// path and syncs the directory. After a crash path holds either the old or
// the new content, never a mix. Local file I/O only, so it takes no context.
//
// perm is applied exactly (not reduced by the umask). On failure the
// temporary file is removed and path is untouched; the error wraps the OS
// error.
func WriteFileSync(path string, data []byte, perm os.FileMode) (err error) {
	dir := filepath.Dir(path)
	f, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp-*")
	if err != nil {
		return fmt.Errorf("fsguard: create temp file in %s: %w", dir, err)
	}
	tmp := f.Name()
	defer func() {
		if err != nil {
			_ = f.Close()
			_ = os.Remove(tmp)
		}
	}()
	if _, err = f.Write(data); err != nil {
		return fmt.Errorf("fsguard: write %s: %w", tmp, err)
	}
	if err = f.Chmod(perm); err != nil {
		return fmt.Errorf("fsguard: chmod %s: %w", tmp, err)
	}
	if err = f.Sync(); err != nil {
		return fmt.Errorf("fsguard: sync %s: %w", tmp, err)
	}
	if err = f.Close(); err != nil {
		return fmt.Errorf("fsguard: close %s: %w", tmp, err)
	}
	if err = os.Rename(tmp, path); err != nil {
		return fmt.Errorf("fsguard: rename %s to %s: %w", tmp, path, err)
	}
	return FsyncDir(dir)
}
