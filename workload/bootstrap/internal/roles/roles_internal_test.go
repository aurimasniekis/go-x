package roles

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// Only limit bytes of a file are read, and one more, and only of a regular
// file.
func TestReadFileLimits(t *testing.T) {
	t.Parallel()
	name := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(name, []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got, err := readFile(name, 3); err != nil || string(got) != "0123" {
		t.Errorf("readFile = %q, %v", got, err)
	}
	if _, err := readFile(os.DevNull, 3); !errors.Is(err, fs.ErrInvalid) {
		t.Errorf("a device: %v", err)
	}
}
