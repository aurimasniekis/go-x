//go:build unix

package trust_test

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"testing"

	"github.com/aurimasniekis/go-x/pki/trust"
)

func entries(t *testing.T, dir string) []string {
	t.Helper()
	list, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range list {
		names = append(names, e.Name())
	}
	return names
}

func mode(t *testing.T, name string) fs.FileMode {
	t.Helper()
	info, err := os.Lstat(name)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

// Not parallel: the umask belongs to the process.
//
//nolint:paralleltest // changes the umask
func TestWriteModesWhateverTheUmask(t *testing.T) {
	base := tempDir(t)
	old := syscall.Umask(0o077)
	t.Cleanup(func() { syscall.Umask(old) })

	p := trust.Plan{Files: []trust.File{
		{Name: "default", Data: []byte("a")},
		{Name: "private", Mode: 0o600, Data: []byte("b")},
		{Name: "open", Mode: 0o777, Data: []byte("c")},
	}}
	for _, dir := range []string{filepath.Join(base, "new", "deep", "trust"), base} {
		if err := p.Write(dir); err != nil {
			t.Fatal(err)
		}
		for name, want := range map[string]fs.FileMode{"default": 0o444, "private": 0o644, "open": 0o755} {
			if got := mode(t, filepath.Join(dir, name)); got != want {
				t.Errorf("%s: mode %o, want %o", name, got, want)
			}
		}
		if got := mode(t, dir); got&0o555 != 0o555 {
			t.Errorf("%s: mode %o", dir, got)
		}
	}
	for _, created := range []string{"new", "new/deep"} {
		if got := mode(t, filepath.Join(base, created)); got != 0o755 {
			t.Errorf("%s: mode %o, want 755", created, got)
		}
	}
}

func TestWriteReplacesAtomically(t *testing.T) {
	t.Parallel()
	dir := tempDir(t)
	name := filepath.Join(dir, "full.pem")
	if err := os.WriteFile(name, []byte("old"), 0o600); err != nil {
		t.Fatal(err)
	}
	reader, err := os.Open(name)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = reader.Close() })

	p := trust.Plan{Files: []trust.File{{Name: "full.pem", Mode: 0o644, Data: []byte("new content")}}}
	if err := p.Write(dir); err != nil {
		t.Fatal(err)
	}
	// A file that was open keeps the old content: it was replaced, not rewritten.
	old := make([]byte, 20)
	n, _ := reader.Read(old)
	if string(old[:n]) != "old" {
		t.Errorf("open reader sees %q", old[:n])
	}
	if got := readFile(t, name); !bytes.Equal(got, []byte("new content")) {
		t.Errorf("content %q", got)
	}
	if got := entries(t, dir); !slices.Equal(got, []string{"full.pem"}) {
		t.Errorf("left behind: %v", got)
	}
}

func TestWriteReplacesALink(t *testing.T) {
	t.Parallel()
	dir := tempDir(t)
	target := filepath.Join(t.TempDir(), "target")
	if err := os.WriteFile(target, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(dir, "a")); err != nil {
		t.Fatal(err)
	}
	if err := (trust.Plan{Files: []trust.File{{Name: "a", Data: []byte("new")}}}).Write(dir); err != nil {
		t.Fatal(err)
	}
	if string(readFile(t, target)) != "keep" || string(readFile(t, filepath.Join(dir, "a"))) != "new" {
		t.Fatal("the link was followed")
	}
}

func TestWriteFailures(t *testing.T) {
	t.Parallel()
	dir := tempDir(t)
	good := trust.File{Name: "a", Data: []byte("1")}
	for name, p := range map[string]trust.Plan{
		"no files": {},
		"path":     {Files: []trust.File{good, {Name: "../b"}}},
		"hidden":   {Files: []trust.File{{Name: ".b"}}},
	} {
		if err := p.Write(dir); !errors.Is(err, trust.ErrInvalidInput) {
			t.Errorf("%s: %v", name, err)
		}
	}
	if err := (trust.Plan{Files: []trust.File{good}}).Write(""); !errors.Is(err, trust.ErrInvalidInput) {
		t.Errorf("no directory: %v", err)
	}
	if got := entries(t, dir); len(got) != 0 {
		t.Fatalf("written although refused: %v", got)
	}

	file := filepath.Join(dir, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{file, filepath.Join(file, "sub")} {
		if err := (trust.Plan{Files: []trust.File{good}}).Write(target); err == nil {
			t.Errorf("Write into %s succeeded", target)
		}
	}

	// A directory in the way of the second file stops the renames there.
	if err := os.Mkdir(filepath.Join(dir, "b"), 0o700); err != nil {
		t.Fatal(err)
	}
	p := trust.Plan{Files: []trust.File{good, {Name: "b"}, {Name: "c"}}}
	if err := p.Write(dir); err == nil {
		t.Fatal("Write over a directory succeeded")
	}
	if got := entries(t, dir); !slices.Equal(got, []string{"a", "b", "file"}) {
		t.Fatalf("left behind: %v", got)
	}
}

// A directory the caller has is not opened up.
func TestWriteLeavesExistingDirectories(t *testing.T) {
	t.Parallel()
	dir := tempDir(t)
	if err := os.Chmod(dir, 0o700); err != nil { //nolint:gosec // a test directory
		t.Fatal(err)
	}
	err := (trust.Plan{Files: []trust.File{{Name: "a"}}}).Write(dir)
	if !errors.Is(err, trust.ErrInvalidInput) {
		t.Fatalf("error = %v", err)
	}
	if got := mode(t, dir); got != 0o700 {
		t.Errorf("mode changed to %o", got)
	}
	if got := entries(t, dir); len(got) != 0 {
		t.Errorf("written although refused: %v", got)
	}
}

// Write checks a plan made by hand as Prepare checks its own.
func TestWriteChecksFiles(t *testing.T) {
	t.Parallel()
	good := trust.File{Name: "a", Data: []byte("1")}
	tests := []struct {
		name  string
		files []trust.File
		err   error
	}{
		{name: "private key", files: []trust.File{good, {Name: "k", Mode: 0o600, Data: keyPEM(t, "PRIVATE KEY")}}, err: trust.ErrPrivateKey},
		{name: "two contents", files: []trust.File{good, {Name: "a", Data: []byte("2")}}, err: trust.ErrConflict},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(tempDir(t), "new")
			if err := (trust.Plan{Files: tc.files}).Write(dir); !errors.Is(err, tc.err) {
				t.Fatalf("error = %v, want %v", err, tc.err)
			}
			if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
				t.Fatalf("something was written: %v", err)
			}
		})
	}
}
