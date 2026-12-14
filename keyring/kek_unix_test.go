//go:build unix

package keyring

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestLoadKEKRefusesFIFO(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "fifo")
	if err := syscall.Mkfifo(path, 0o600); err != nil {
		t.Skipf("mkfifo: %v", err)
	}
	// A regression blocks in open and the test times out.
	if _, err := LoadKEK(path); !errors.Is(err, ErrKEKFile) {
		t.Fatalf("LoadKEK(fifo) error = %v, want ErrKEKFile", err)
	}
	if _, err := DevKEKFile(path); !errors.Is(err, ErrKEKFile) {
		t.Fatalf("DevKEKFile(fifo) error = %v, want ErrKEKFile", err)
	}
}

func TestOwnerAllowed(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "f")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	euid := os.Geteuid()
	tests := []struct {
		name string
		euid int
		want bool
	}{
		{"owner", euid, true},
		{"other user", euid + 1, euid == 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := ownerAllowed(fi, tc.euid); got != tc.want {
				t.Errorf("ownerAllowed = %v, want %v", got, tc.want)
			}
		})
	}
	if !kekOwnerOK(fi) {
		t.Error("kekOwnerOK refused a file owned by the current user")
	}
}

func TestSyncDir(t *testing.T) {
	t.Parallel()
	if err := syncDir(t.TempDir()); err != nil {
		t.Errorf("syncDir(existing) = %v", err)
	}
	if err := syncDir(filepath.Join(t.TempDir(), "missing")); err == nil {
		t.Error("syncDir(missing) = nil, want error")
	}
}
