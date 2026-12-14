package fsguard_test

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/aurimasniekis/go-x/fsguard"
)

func TestCheckPrivate(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("mode bits are not meaningful")
	}
	tests := []struct {
		name    string
		isDir   bool
		mode    os.FileMode
		wantErr bool
	}{
		{"dir 0700", true, 0o700, false},
		{"dir 0750", true, 0o750, true},
		{"dir 0705", true, 0o705, true},
		{"file 0600", false, 0o600, false},
		{"file 0400", false, 0o400, false},
		{"file 0640", false, 0o640, true},
		{"file 0604", false, 0o604, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p := filepath.Join(t.TempDir(), "x")
			if tt.isDir {
				if err := os.Mkdir(p, 0o700); err != nil {
					t.Fatal(err)
				}
			} else if err := os.WriteFile(p, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(p, tt.mode); err != nil {
				t.Fatal(err)
			}
			err := fsguard.CheckPrivate(p)
			if (err != nil) != tt.wantErr {
				t.Fatalf("err = %v, wantErr %v", err, tt.wantErr)
			}
			if tt.wantErr && !errors.Is(err, fsguard.ErrNotPrivate) {
				t.Fatalf("err = %v, want ErrNotPrivate", err)
			}
		})
	}
}

func TestCheckPrivateMissing(t *testing.T) {
	t.Parallel()
	err := fsguard.CheckPrivate(filepath.Join(t.TempDir(), "none"))
	if !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("err = %v", err)
	}
}

func TestCheckPrivateForeignOwner(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 || runtime.GOOS == "windows" {
		t.Skip("needs a path owned by another user and a non-root caller")
	}
	// The filesystem root is owned by root and mode-checked first, so use a
	// root-owned private path when one exists.
	for _, p := range []string{"/root", "/var/root"} {
		fi, err := os.Stat(p)
		if err != nil || fi.Mode().Perm()&0o077 != 0 {
			continue
		}
		if err := fsguard.CheckPrivate(p); !errors.Is(err, fsguard.ErrNotPrivate) {
			t.Fatalf("CheckPrivate(%s) = %v", p, err)
		}
		return
	}
	t.Skip("no private path owned by another user")
}

func TestPrepareDir(t *testing.T) {
	t.Parallel()
	if runtime.GOOS == "windows" {
		t.Skip("mode bits are not meaningful")
	}
	tests := []struct {
		name    string
		subdirs []string
		prep    func(t *testing.T, dir string)
		wantErr error
	}{
		{name: "creates all", subdirs: []string{"backups", "a/b"}},
		{name: "no subdirs"},
		{name: "existing private", subdirs: []string{"x"}, prep: func(t *testing.T, dir string) {
			t.Helper()
			if err := os.MkdirAll(filepath.Join(dir, "x"), 0o700); err != nil {
				t.Fatal(err)
			}
		}},
		{name: "loose subdir", subdirs: []string{"x"}, wantErr: fsguard.ErrNotPrivate, prep: func(t *testing.T, dir string) {
			t.Helper()
			if err := os.MkdirAll(filepath.Join(dir, "x"), 0o755); err != nil { //nolint:gosec // loose on purpose
				t.Fatal(err)
			}
			if err := os.Chmod(filepath.Join(dir, "x"), 0o755); err != nil { //nolint:gosec // loose on purpose
				t.Fatal(err)
			}
		}},
		{name: "empty subdir", subdirs: []string{""}, wantErr: fsguard.ErrInvalidPath},
		{name: "absolute subdir", subdirs: []string{"/etc"}, wantErr: fsguard.ErrInvalidPath},
		{name: "escaping subdir", subdirs: []string{"../x"}, wantErr: fsguard.ErrInvalidPath},
		{name: "subdir is file", subdirs: []string{"f"}, prep: func(t *testing.T, dir string) {
			t.Helper()
			if err := os.WriteFile(filepath.Join(dir, "f"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}, wantErr: fsguard.ErrInvalidPath},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			dir := filepath.Join(t.TempDir(), "data")
			if err := os.Mkdir(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if tt.prep != nil {
				tt.prep(t, dir)
			}
			err := fsguard.PrepareDir(dir, tt.subdirs...)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("err = %v, want %v", err, tt.wantErr)
			}
			if tt.wantErr != nil {
				return
			}
			for _, s := range tt.subdirs {
				fi, err := os.Stat(filepath.Join(dir, s))
				if err != nil || !fi.IsDir() || fi.Mode().Perm() != 0o700 {
					t.Fatalf("%s: %v %v", s, fi, err)
				}
			}
		})
	}
}

func TestPrepareDirCreatesMissing(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "a", "b")
	if err := fsguard.PrepareDir(dir, "s"); err != nil {
		t.Fatal(err)
	}
	if fi, err := os.Stat(dir); err != nil || fi.Mode().Perm() != 0o700 {
		t.Fatalf("%v %v", fi, err)
	}
}

func TestPrepareDirErrors(t *testing.T) {
	t.Parallel()
	base := t.TempDir()
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	loose := filepath.Join(base, "loose")
	if err := os.Mkdir(loose, 0o755); err != nil { //nolint:gosec // loose on purpose
		t.Fatal(err)
	}
	if err := os.Chmod(loose, 0o755); err != nil { //nolint:gosec // loose on purpose
		t.Fatal(err)
	}
	tests := []struct {
		name string
		dir  string
		want error
	}{
		{"is a file", file, nil},
		{"under a file", filepath.Join(file, "sub"), nil},
		{"loose dir", loose, fsguard.ErrNotPrivate},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			err := fsguard.PrepareDir(tt.dir)
			if err == nil || (tt.want != nil && !errors.Is(err, tt.want)) {
				t.Fatalf("err = %v", err)
			}
		})
	}
}
