//go:build unix

package keyring

import (
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// kekOwnerOK reports whether the file described by fi is owned by the
// effective user or by root.
func kekOwnerOK(fi fs.FileInfo) bool { return ownerAllowed(fi, os.Geteuid()) }

// ownerAllowed reports whether fi is owned by euid or by root. A file
// without ownership information is accepted.
func ownerAllowed(fi fs.FileInfo, euid int) bool {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return true
	}
	return int(st.Uid) == euid || st.Uid == 0
}

// kekCheckPerm reports whether the permission bits give access to group
// or others.
func kekCheckPerm(perm fs.FileMode) bool { return perm&0o077 != 0 }

// syncDir flushes the directory entries of dir to disk.
func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return fmt.Errorf("open directory: %w", err)
	}
	err = d.Sync()
	if cerr := d.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("sync directory: %w", err)
	}
	return nil
}
