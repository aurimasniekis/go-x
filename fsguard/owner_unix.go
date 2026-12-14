//go:build unix

package fsguard

import (
	"os"
	"syscall"
)

// foreignOwner returns the owning uid and true when fi is owned by someone
// other than the effective user.
func foreignOwner(fi os.FileInfo) (uid int, foreign bool) {
	if st, ok := fi.Sys().(*syscall.Stat_t); ok && int(st.Uid) != os.Geteuid() {
		return int(st.Uid), true
	}
	return 0, false
}
