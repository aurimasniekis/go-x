//go:build linux

package fsguard

import (
	"fmt"
	"syscall"
)

// linuxName maps a statfs f_type magic number of a network or shared
// filesystem to its name, and any other type to "".
func linuxName(magic int64) string {
	switch magic {
	case 0x6969:
		return "nfs"
	case 0x517B:
		return "smb"
	case 0xFF534D42:
		return "cifs"
	case 0xFE534D42:
		return "smb2"
	case 0x65735546:
		return "fuse"
	case 0x01021997:
		return "9p"
	case 0x00C36400:
		return "ceph"
	case 0x5346414F:
		return "afs"
	case 0x73757245:
		return "coda"
	case 0x01161970:
		return "gfs2"
	case 0x7461636F:
		return "ocfs2"
	case 0x47504653:
		return "gpfs"
	case 0x013111A8:
		return "ibrix"
	case 0x6B414653:
		return "kafs"
	case 0x0BD00BD0:
		return "lustre" //nolint:misspell // Lustre is a filesystem name
	}
	return ""
}

// fsType returns the name of dir's filesystem when it is a known network
// one, and "" for anything else.
func fsType(dir string) (string, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(dir, &st); err != nil {
		return "", fmt.Errorf("statfs: %w", err)
	}
	return linuxName(int64(st.Type)), nil //nolint:unconvert // Type width differs by arch
}
