//go:build unix

package interactive

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestLookPath(t *testing.T) {
	// Not parallel: it changes the working directory.
	dir, bin := t.TempDir(), t.TempDir()
	for _, d := range []string{dir, bin} {
		//nolint:gosec // the file must be executable
		if err := os.WriteFile(filepath.Join(d, "tool"), []byte("#!/bin/sh\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(dir)
	tests := []struct {
		name    string
		environ []string
		want    string
		wantErr bool
	}{
		{"unset PATH never searches the working directory", nil, "", true},
		{"empty PATH", []string{"PATH="}, "", true},
		{"empty entry skipped", []string{"PATH=:" + bin}, filepath.Join(bin, "tool"), false},
		{"found", []string{"PATH=" + bin}, filepath.Join(bin, "tool"), false},
		{"slash kept", []string{"PATH="}, "./tool", false},
	}
	for _, tt := range tests {
		name := "tool"
		if tt.name == "slash kept" {
			name = "./tool"
		}
		got, err := lookPath(name, tt.environ)
		if tt.wantErr {
			if _, ok := errors.AsType[*exec.Error](err); !ok {
				t.Errorf("%s: err = %v, want exec.Error", tt.name, err)
			}
			continue
		}
		if err != nil || got != tt.want {
			t.Errorf("%s: = %q, %v; want %q", tt.name, got, err, tt.want)
		}
	}
}
