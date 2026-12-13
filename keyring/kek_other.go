//go:build !unix

package keyring

import "io/fs"

// kekOwnerOK always accepts: ownership is not checked on this platform.
func kekOwnerOK(fs.FileInfo) bool { return true }

// kekCheckPerm never refuses: this platform's permission bits do not
// describe access (Windows reports 0666), so only ACLs would, and they are
// not checked.
func kekCheckPerm(fs.FileMode) bool { return false }

// syncDir does nothing: directories cannot be synced on this platform.
func syncDir(string) error { return nil }
