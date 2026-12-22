package sqlbackup

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/aurimasniekis/go-x/fsguard"
)

// stampLayout is fixed width, so names with it sort by time.
const stampLayout = "20060102T150405.000Z"

type contextReader struct {
	ctx context.Context //nolint:containedctx // lives for one io.Copy
	r   io.Reader
}

func (c contextReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, fmt.Errorf("sqlbackup: %w", err)
	}
	return c.r.Read(p) //nolint:wrapcheck // io.EOF must pass through unchanged
}

// copySum copies r to w and returns the number of bytes and their SHA-256.
func copySum(ctx context.Context, w io.Writer, r io.Reader) (int64, string, error) {
	h := sha256.New()
	n, err := io.Copy(io.MultiWriter(w, h), contextReader{ctx: ctx, r: r})
	if err != nil {
		return n, "", fmt.Errorf("sqlbackup: copy: %w", err)
	}
	return n, hex.EncodeToString(h.Sum(nil)), nil
}

func fileSum(ctx context.Context, path string) (int64, string, error) {
	f, err := os.Open(path)
	if err != nil {
		return 0, "", fmt.Errorf("sqlbackup: %w", err)
	}
	defer func() { _ = f.Close() }()
	return copySum(ctx, io.Discard, f)
}

// writeNew creates the file path with mode, fills it through fill and syncs
// it. The file must not exist.
func writeNew(path string, mode fs.FileMode, fill func(w io.Writer) error) (err error) {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return fmt.Errorf("sqlbackup: %w", err)
	}
	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("sqlbackup: %w", cerr)
		}
	}()
	if err := fill(f); err != nil {
		return err
	}
	if err := f.Chmod(mode); err != nil {
		return fmt.Errorf("sqlbackup: %w", err)
	}
	if err := f.Sync(); err != nil {
		return fmt.Errorf("sqlbackup: %w", err)
	}
	return nil
}

func syncFile(path string) error {
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("sqlbackup: %w", err)
	}
	err = f.Sync()
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("sqlbackup: sync %s: %w", path, err)
	}
	return nil
}

// syncDir makes renames in dir durable. Not every platform can sync a
// directory, so a failure is only returned where it can.
func syncDir(dir string) error {
	if err := fsguard.FsyncDir(dir); err != nil && !errors.Is(err, errors.ErrUnsupported) && filepath.Separator == '/' {
		return fmt.Errorf("sqlbackup: %w", err)
	}
	return nil
}

func exists(path string) (bool, error) {
	_, err := os.Lstat(path)
	switch {
	case err == nil:
		return true, nil
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	default:
		return false, fmt.Errorf("sqlbackup: %w", err)
	}
}

// publish gives the finished file tmp the name dst, refusing to replace an
// existing file. A hard link does that atomically; without hard link support
// it checks and renames.
func publish(tmp, dst string) error {
	err := os.Link(tmp, dst)
	if err == nil {
		return nil
	}
	if errors.Is(err, fs.ErrExist) {
		return fmt.Errorf("%w: %s", ErrExists, dst)
	}
	found, err := exists(dst)
	if err != nil {
		return err
	}
	if found {
		return fmt.Errorf("%w: %s", ErrExists, dst)
	}
	if err := os.Rename(tmp, dst); err != nil {
		return fmt.Errorf("sqlbackup: %w", err)
	}
	return nil
}
