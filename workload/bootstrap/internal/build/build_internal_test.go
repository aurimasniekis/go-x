package build

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/bootstrap/internal/manifest"
)

func TestGoflags(t *testing.T) {
	t.Parallel()
	tests := map[string]struct {
		env  []string
		want string
	}{
		"none":         {nil, "-trimpath"},
		"only -p":      {[]string{"GOFLAGS=-tags=x -p=2 -race"}, "-trimpath -p=2"},
		"two dashes":   {[]string{"GOFLAGS=--p=3"}, "-trimpath --p=3"},
		"last entry":   {[]string{"GOFLAGS=-p=2", "GOFLAGS=-p=5"}, "-trimpath -p=5"},
		"not in other": {[]string{"CGO_FLAGS=-p=2"}, "-trimpath"},
	}
	for name, tt := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if got := goflags(tt.env); got != tt.want {
				t.Errorf("goflags = %q, want %q", got, tt.want)
			}
		})
	}
}

// A link in place of a temporary file must not lead the build to another file.
func TestWriteManifestFollowsNoLink(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	other := filepath.Join(t.TempDir(), "other")
	if err := os.WriteFile(other, []byte("keep"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(dir, "."+manifest.File+".tmp")); err != nil {
		t.Skipf("no symbolic links: %v", err)
	}
	if err := writeManifest(dir, manifest.Manifest{Protocol: 1}); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(other); err != nil || string(got) != "keep" {
		t.Errorf("the other file holds %q, %v", got, err)
	}
	info, err := os.Lstat(filepath.Join(dir, manifest.File))
	if err != nil || !info.Mode().IsRegular() || info.Mode().Perm() != 0o644 {
		t.Errorf("manifest: %v, %v", info, err)
	}
}

// A child of the go command that holds its output open does not keep Run
// waiting after its context ended. The test changes PATH, so it is not
// parallel.
func TestRunEndsWhenCancelled(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("needs a shell script as the go command")
	}
	bin := t.TempDir()
	script := "#!/bin/sh\nsleep 40 &\nwait\n"
	if err := os.WriteFile(filepath.Join(bin, "go"), []byte(script), 0o700); err != nil { //nolint:gosec // G306: it must run
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	start := time.Now()
	err := Run(ctx, Options{Out: t.TempDir()})
	if !errors.Is(err, ErrBuild) {
		t.Errorf("error = %v, want ErrBuild", err)
	}
	if took := time.Since(start); took > 30*time.Second {
		t.Errorf("Run returned after %s", took)
	}
}
