package keyring_test

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/aurimasniekis/go-x/keyring"
)

func writeFile(t *testing.T, dir, name, content string, mode fs.FileMode) string {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path, []byte(content), mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil { // WriteFile is subject to the umask
		t.Fatal(err)
	}
	return path
}

func TestLoadKEK(t *testing.T) {
	t.Parallel()
	good := kek(7)
	enc := keyring.EncodeKEK(good)
	tests := []struct {
		name    string
		content string
		mode    fs.FileMode
		want    error
		wantKEK bool
	}{
		{"mode 0600", enc + "\n", 0o600, nil, true},
		{"mode 0400", enc, 0o400, nil, true},
		{"surrounding space", "  " + enc + "\r\n\n", 0o600, nil, true},
		{"group readable", enc, 0o640, keyring.ErrKEKFile, false},
		{"world readable", enc, 0o604, keyring.ErrKEKFile, false},
		{"group writable", enc, 0o620, keyring.ErrKEKFile, false},
		{"too short", keyring.EncodeKEK(good[:16]), 0o600, keyring.ErrInvalidKEK, false},
		{"too long", keyring.EncodeKEK(append(bytes.Clone(good), 1)), 0o600, keyring.ErrInvalidKEK, false},
		{"empty", "", 0o600, keyring.ErrInvalidKEK, false},
		{"not base64", "!!not base64!!", 0o600, keyring.ErrInvalidKEK, false},
		{"all zero", keyring.EncodeKEK(make([]byte, keyring.KEKSize)), 0o600, keyring.ErrInvalidKEK, false},
		{"oversized", strings.Repeat("A", 2000), 0o600, keyring.ErrKEKFile, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := writeFile(t, t.TempDir(), "kek", tc.content, tc.mode)
			got, err := keyring.LoadKEK(path)
			if !errors.Is(err, tc.want) {
				t.Fatalf("LoadKEK error = %v, want %v", err, tc.want)
			}
			if tc.wantKEK != bytes.Equal(got, good) {
				t.Fatalf("LoadKEK key match = %v, want %v", !tc.wantKEK, tc.wantKEK)
			}
			if err != nil && strings.Contains(err.Error(), enc) {
				t.Fatalf("error contains the key: %v", err)
			}
		})
	}
}

func TestLoadKEKFileProblems(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	link := filepath.Join(dir, "link")
	target := writeFile(t, dir, "target", keyring.EncodeKEK(kek(3)), 0o600)
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		path string
		want []error
		ok   bool
	}{
		{"missing", filepath.Join(dir, "missing"), []error{keyring.ErrKEKFile, fs.ErrNotExist}, false},
		{"directory", dir, []error{keyring.ErrKEKFile}, false},
		{"symlink to a good file", link, nil, true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := keyring.LoadKEK(tc.path)
			if tc.ok != (err == nil) {
				t.Fatalf("LoadKEK error = %v, want ok=%v", err, tc.ok)
			}
			for _, want := range tc.want {
				if !errors.Is(err, want) {
					t.Errorf("LoadKEK error = %v, want %v", err, want)
				}
			}
			if tc.ok && !bytes.Equal(got, kek(3)) {
				t.Error("wrong key")
			}
		})
	}
}

func TestLoadKEKEnv(t *testing.T) {
	good := kek(9)
	tests := []struct {
		name  string
		value string
		want  error
		ok    bool
	}{
		{"set", keyring.EncodeKEK(good), nil, true},
		{"unpadded", strings.TrimRight(keyring.EncodeKEK(good), "="), nil, true},
		{"padded with space", " " + keyring.EncodeKEK(good) + "\n", nil, true},
		{"unset", "", keyring.ErrKEKNotSet, false},
		{"short", keyring.EncodeKEK(good[:8]), keyring.ErrInvalidKEK, false},
		{"garbage", "%%%", keyring.ErrInvalidKEK, false},
		{"all zero", keyring.EncodeKEK(make([]byte, keyring.KEKSize)), keyring.ErrInvalidKEK, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) { // not parallel: t.Setenv
			t.Setenv("GOX_TEST_KEK", tc.value)
			got, err := keyring.LoadKEKEnv("GOX_TEST_KEK")
			if !errors.Is(err, tc.want) {
				t.Fatalf("LoadKEKEnv error = %v, want %v", err, tc.want)
			}
			if tc.ok != bytes.Equal(got, good) {
				t.Fatalf("LoadKEKEnv key match = %v, want %v", !tc.ok, tc.ok)
			}
			if err != nil && tc.value != "" && strings.Contains(err.Error(), tc.value) {
				t.Fatalf("error contains the value: %v", err)
			}
			if err != nil && !strings.Contains(err.Error(), "GOX_TEST_KEK") {
				t.Fatalf("error does not name the variable: %v", err)
			}
		})
	}
}

func TestWriteKEKFile(t *testing.T) {
	t.Parallel()
	good := kek(5)
	tests := []struct {
		name string
		kek  []byte
		want error
	}{
		{"ok", good, nil},
		{"short", good[:31], keyring.ErrInvalidKEK},
		{"all zero", make([]byte, keyring.KEKSize), keyring.ErrInvalidKEK},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := filepath.Join(t.TempDir(), "kek")
			err := keyring.WriteKEKFile(path, tc.kek)
			if !errors.Is(err, tc.want) {
				t.Fatalf("WriteKEKFile error = %v, want %v", err, tc.want)
			}
			if tc.want != nil {
				if _, err := os.Stat(path); !errors.Is(err, fs.ErrNotExist) {
					t.Fatalf("file exists after a failed write: %v", err)
				}
				return
			}
			fi, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			if fi.Mode().Perm() != 0o600 {
				t.Errorf("mode = %04o, want 0600", fi.Mode().Perm())
			}
			got, err := keyring.LoadKEK(path)
			if err != nil || !bytes.Equal(got, tc.kek) {
				t.Fatalf("LoadKEK after write = %v, %v", got != nil, err)
			}
			entries, _ := os.ReadDir(filepath.Dir(path))
			if len(entries) != 1 {
				t.Errorf("directory has %d entries, want only the key file", len(entries))
			}
		})
	}
}

func TestWriteKEKFileRefusals(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	existing := writeFile(t, dir, "kek", "keep me", 0o600)
	tests := []struct {
		name string
		path string
		want []error
	}{
		{"exists", existing, []error{keyring.ErrKEKFile, fs.ErrExist}},
		{"missing directory", filepath.Join(dir, "no", "kek"), []error{keyring.ErrKEKFile, fs.ErrNotExist}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := keyring.WriteKEKFile(tc.path, kek(1))
			for _, want := range tc.want {
				if !errors.Is(err, want) {
					t.Errorf("WriteKEKFile error = %v, want %v", err, want)
				}
			}
		})
	}
	if b, _ := os.ReadFile(existing); string(b) != "keep me" {
		t.Error("existing file was overwritten")
	}
}

func TestDevKEKFile(t *testing.T) {
	t.Parallel()
	t.Run("creates then reuses", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "data", "dev-kek")
		first, err := keyring.DevKEKFile(path)
		if err != nil || len(first) != keyring.KEKSize {
			t.Fatalf("first = %d bytes, %v", len(first), err)
		}
		second, err := keyring.DevKEKFile(path)
		if err != nil || !bytes.Equal(first, second) {
			t.Fatalf("second differs or failed: %v", err)
		}
		fi, err := os.Stat(filepath.Dir(path))
		if err != nil || fi.Mode().Perm() != 0o700 {
			t.Errorf("directory = %v, %v; want mode 0700", fi, err)
		}
	})
	t.Run("refuses a loose file", func(t *testing.T) {
		t.Parallel()
		path := writeFile(t, t.TempDir(), "dev-kek", keyring.EncodeKEK(kek(2)), 0o644)
		if _, err := keyring.DevKEKFile(path); !errors.Is(err, keyring.ErrKEKFile) {
			t.Fatalf("error = %v, want ErrKEKFile", err)
		}
	})
	t.Run("directory cannot be created", func(t *testing.T) {
		t.Parallel()
		blocker := writeFile(t, t.TempDir(), "file", "x", 0o600)
		if _, err := keyring.DevKEKFile(filepath.Join(blocker, "dev-kek")); !errors.Is(err, keyring.ErrKEKFile) {
			t.Fatalf("error = %v, want ErrKEKFile", err)
		}
	})
	t.Run("concurrent callers agree", func(t *testing.T) {
		t.Parallel()
		path := filepath.Join(t.TempDir(), "dev-kek")
		const n = 8
		keys := make([][]byte, n)
		errs := make([]error, n)
		var wg sync.WaitGroup
		for i := range n {
			wg.Go(func() { keys[i], errs[i] = keyring.DevKEKFile(path) })
		}
		wg.Wait()
		for i := range n {
			if errs[i] != nil {
				t.Fatalf("caller %d: %v", i, errs[i])
			}
			if !bytes.Equal(keys[i], keys[0]) {
				t.Fatalf("caller %d got a different key", i)
			}
		}
	})
}
