//go:build !unix

package sqlitedb

import (
	"errors"
	"fmt"
	"io/fs"
)

type fileLock struct{}

func acquireLock(path string, _ fs.FileMode) (*fileLock, error) {
	return nil, fmt.Errorf("sqlitedb: lock %s: %w", path, errors.ErrUnsupported)
}

func (*fileLock) release() error { return nil }
