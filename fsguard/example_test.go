package fsguard_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/aurimasniekis/go-x/fsguard"
)

// Start a service on its data directory: create it private, refuse network
// storage, and take the single-owner lock.
func Example() {
	dir, _ := os.MkdirTemp("", "fsguard-example-")
	defer func() { _ = os.RemoveAll(dir) }()
	data := filepath.Join(dir, "data")

	if err := fsguard.PrepareDir(data, "backups"); err != nil {
		fmt.Println(err)
		return
	}
	if err := fsguard.CheckLocal(data); errors.Is(err, fsguard.ErrNetworkFS) {
		fmt.Println("network filesystem")
		return
	}
	lock, err := fsguard.AcquireLock(filepath.Join(data, "LOCK"))
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = lock.Close() }()
	fmt.Println("running")
	// Output: running
}

// AcquireLock fails with a LockedError that names the holder's PID. Here the
// holder is this process, so the error carries its own PID.
func ExampleAcquireLock() {
	dir, _ := os.MkdirTemp("", "fsguard-example-")
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "LOCK")

	first, err := fsguard.AcquireLock(path)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = first.Close() }()

	_, err = fsguard.AcquireLock(path)
	var locked *fsguard.LockedError
	fmt.Println(errors.Is(err, fsguard.ErrLocked), errors.As(err, &locked) && locked.PID == os.Getpid())
	// Output: true true
}

// PrepareDir creates a private directory and its subdirectories.
func ExamplePrepareDir() {
	dir, _ := os.MkdirTemp("", "fsguard-example-")
	defer func() { _ = os.RemoveAll(dir) }()

	err := fsguard.PrepareDir(filepath.Join(dir, "data"), "backups", "tmp")
	fmt.Println(err)
	// Output: <nil>
}

// CheckPrivate rejects a path other users can reach.
func ExampleCheckPrivate() {
	dir, _ := os.MkdirTemp("", "fsguard-example-")
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "secret")
	_ = os.WriteFile(path, nil, 0o600)
	fmt.Println(fsguard.CheckPrivate(path))

	_ = os.Chmod(path, 0o644) //nolint:gosec // loose on purpose
	err := fsguard.CheckPrivate(path)
	fmt.Println(errors.Is(err, fsguard.ErrNotPrivate))
	// Output:
	// <nil>
	// true
}

// CheckLocal returns an error wrapping ErrNetworkFS for NFS, SMB, FUSE and
// similar mounts; a temporary directory is local.
func ExampleCheckLocal() {
	dir, _ := os.MkdirTemp("", "fsguard-example-")
	defer func() { _ = os.RemoveAll(dir) }()
	fmt.Println(errors.Is(fsguard.CheckLocal(dir), fsguard.ErrNetworkFS))
	// Output: false
}

// WriteFileSync replaces a file atomically and durably.
func ExampleWriteFileSync() {
	dir, _ := os.MkdirTemp("", "fsguard-example-")
	defer func() { _ = os.RemoveAll(dir) }()
	path := filepath.Join(dir, "state.json")

	_ = fsguard.WriteFileSync(path, []byte("v1"), 0o600)
	_ = fsguard.WriteFileSync(path, []byte("v2"), 0o600)
	b, _ := os.ReadFile(path)
	fmt.Println(string(b))
	// Output: v2
}

// FsyncDir makes a rename or file creation durable.
func ExampleFsyncDir() {
	dir, _ := os.MkdirTemp("", "fsguard-example-")
	defer func() { _ = os.RemoveAll(dir) }()
	_ = os.WriteFile(filepath.Join(dir, "a.tmp"), []byte("x"), 0o600)
	_ = os.Rename(filepath.Join(dir, "a.tmp"), filepath.Join(dir, "a"))
	fmt.Println(fsguard.FsyncDir(dir))
	// Output: <nil>
}
