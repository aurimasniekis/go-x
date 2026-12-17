package dist

import (
	"net/http"
	"net/url"
	"os"
	"syscall"
)

// PlatformFor exposes the platform mapping with an alternative root for the musl check.
func PlatformFor(goos, goarch, root string) (string, error) { return platformFor(goos, goarch, root) }

// Hashes returns how many full binary hashes the manager made.
func (m *Manager) Hashes() int64 { return m.hashes.Load() }

// Wait waits for the background installs started so far.
func (m *Manager) Wait() { m.wg.Wait() }

// SetAfterHold installs a hook that runs right after Acquire took its hold.
func (m *Manager) SetAfterHold(fn func(Resolution)) { m.afterHold = fn }

// RefuseReadOnlyDirRename makes the manager refuse, like macOS, to rename a directory its owner cannot write.
func (m *Manager) RefuseReadOnlyDirRename() {
	m.renameDir = func(oldpath, newpath string) error {
		fi, err := os.Lstat(oldpath)
		if err == nil && fi.IsDir() && fi.Mode().Perm()&0o200 == 0 {
			return &os.LinkError{Op: "rename", Old: oldpath, New: newpath, Err: syscall.EACCES}
		}
		return os.Rename(oldpath, newpath)
	}
}

// SetRenameDir replaces the rename of version directories.
func (m *Manager) SetRenameDir(fn func(oldpath, newpath string) error) { m.renameDir = fn }

// CheckRedirect exposes the manager's redirect policy for base.
func CheckRedirect(base string) func(string, int) error {
	u, _ := url.Parse(base)
	return func(target string, via int) error {
		t, _ := url.Parse(target)
		return sameHostRedirects(u)(&http.Request{URL: t}, make([]*http.Request, via))
	}
}
