//go:build unix

package endpoint

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
)

// Kind is what an endpoint path holds.
type Kind int

// Endpoint kinds.
const (
	// Missing: nothing is there.
	Missing Kind = iota
	// Socket: a Unix socket, or a symbolic link to one.
	Socket
	// TCP: a regular file, an hc-tcp1 record.
	TCP
)

// Classify says what path holds, as hc decides between a Unix socket and
// an hc-tcp1 record. A symbolic link to anything but a socket returns
// ErrRecord. Anything that is neither a regular file nor a symbolic
// link is treated as a socket, for the dial to report.
func Classify(path string) (Kind, error) {
	fi, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return Missing, nil
	case err != nil:
		return Missing, fmt.Errorf("endpoint: %w", err)
	case fi.Mode()&fs.ModeSymlink != 0:
		target, err := os.Stat(path)
		if err == nil && target.Mode()&fs.ModeSocket != 0 {
			return Socket, nil
		}
		return Missing, fmt.Errorf("%w: refusing a symbolic link to something other than a socket", ErrRecord)
	case fi.Mode().IsRegular():
		return TCP, nil
	default:
		return Socket, nil
	}
}

// ReadRecord reads and checks an hc-tcp1 record as hc does: its parent
// must be a real directory owned by this user and not world-writable,
// and the record a regular file (not a link) owned by this user, with
// one link, no group or other permissions, and at most MaxRecord bytes.
// Failed checks return ErrRecord.
func ReadRecord(path string) (Record, error) {
	euid := os.Geteuid()
	parent := filepath.Dir(path)
	pi, err := os.Lstat(parent)
	if err != nil {
		return Record{}, fmt.Errorf("endpoint: %w", err)
	}
	if !pi.IsDir() {
		return Record{}, fmt.Errorf("%w: its folder must be a real directory", ErrRecord)
	}
	if st, ok := pi.Sys().(*syscall.Stat_t); !ok || int(st.Uid) != euid {
		return Record{}, fmt.Errorf("%w: its folder is not owned by this user", ErrRecord)
	}
	if pi.Mode().Perm()&0o002 != 0 {
		return Record{}, fmt.Errorf("%w: its folder is world-writable", ErrRecord)
	}
	f, err := os.OpenFile(path, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return Record{}, fmt.Errorf("%w: %w", ErrRecord, err)
	}
	defer func() { _ = f.Close() }()
	fi, err := f.Stat()
	if err != nil {
		return Record{}, fmt.Errorf("endpoint: %w", err)
	}
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !fi.Mode().IsRegular() || !ok || int(st.Uid) != euid || st.Nlink != 1 || fi.Mode().Perm()&0o077 != 0 {
		return Record{}, fmt.Errorf("%w: it failed the ownership and mode check", ErrRecord)
	}
	b, err := io.ReadAll(io.LimitReader(f, MaxRecord+1))
	if err != nil {
		return Record{}, fmt.Errorf("endpoint: %w", err)
	}
	return ParseRecord(b)
}
