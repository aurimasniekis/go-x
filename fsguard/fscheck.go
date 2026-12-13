package fsguard

import (
	"fmt"
)

// isNetworkFS reports whether name is one of the filesystem type names (Linux statfs types translated
// by name, macOS f_fstypename as is) treated as network or shared storage.
func isNetworkFS(name string) bool {
	switch name {
	case "nfs", "smb", "smb2", "cifs", "smbfs", "afpfs", "webdav", "fuse",
		"macfuse", "osxfuse", "9p", "ceph", "afs", "coda", "gfs2", "ocfs2",
		"gpfs", "ibrix", "kafs", "lustre": //nolint:misspell // Lustre is a filesystem name
		return true
	}
	return false
}

// CheckLocal refuses a directory on a network or shared filesystem (NFS,
// SMB, FUSE, 9p, cluster filesystems), where file locking and fsync do not
// hold and databases corrupt. The error wraps [ErrNetworkFS] and names the
// filesystem; a directory that cannot be examined returns the wrapped OS
// error. On platforms other than Linux and macOS it always returns nil.
//
// FUSE is treated as network storage because most FUSE mounts are remote or
// userspace filesystems with weaker guarantees; move the directory or skip
// the check when that is wrong for you.
func CheckLocal(dir string) error { return checkLocal(dir, fsType) }

func checkLocal(dir string, probe func(string) (string, error)) error {
	name, err := probe(dir)
	if err != nil {
		return fmt.Errorf("fsguard: statfs %s: %w", dir, err)
	}
	if isNetworkFS(name) {
		return fmt.Errorf("%w: %s is on a %s filesystem; use local storage", ErrNetworkFS, dir, name)
	}
	return nil
}
