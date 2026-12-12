package headless_test

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"

	"github.com/aurimasniekis/go-x/claude/headless"
	"github.com/aurimasniekis/go-x/claude/headless/headlesstest"
)

var (
	configFS = fstest.MapFS{
		"settings.json":     {Data: []byte(`{"model":"haiku"}`)},
		"agents/doc.md":     {Data: []byte("# doc")},
		"CLAUDE.md":         {Data: []byte("be brief")},
		"skills/x/SKILL.md": {Data: []byte("skill")},
	}
	workFS = fstest.MapFS{"main.go": {Data: []byte("package main")}}
)

func TestUploadsToTargets(t *testing.T) {
	t.Parallel()
	f, c := fake(t, turn("ok"))
	root := t.TempDir()
	cfgDir, files := filepath.Join(root, "cfg"), filepath.Join(root, "work")
	if _, err := c.Run(t.Context(), "hi", headless.WithConfigFS(workFS, "/ignored"), headless.WithConfigFS(configFS, cfgDir), headless.WithFiles(files, workFS)); err != nil {
		t.Fatal(err)
	}
	call := calls(t, f)[0]
	if v, _ := call.Getenv("CLAUDE_CONFIG_DIR"); v != cfgDir {
		t.Errorf("CLAUDE_CONFIG_DIR = %q, want %q", v, cfgDir)
	}
	if call.Dir == files {
		t.Errorf("claude ran in a non-temporary upload %q", call.Dir)
	}
	// Uploads to given targets stay.
	for _, p := range []string{filepath.Join(cfgDir, "skills", "x", "SKILL.md"), filepath.Join(files, "main.go")} {
		if _, err := os.Stat(p); err != nil {
			t.Error(err)
		}
	}
	// A second run cannot write over them.
	if _, err := c.Run(t.Context(), "hi", headless.WithConfigFS(configFS, cfgDir)); !errors.Is(err, fs.ErrExist) {
		t.Errorf("second upload = %v, want fs.ErrExist", err)
	}
	cmd, err := c.Command(headless.WithConfigFS(configFS, cfgDir))
	if err != nil || cmd.Env[len(cmd.Env)-1] != "CLAUDE_CONFIG_DIR="+cfgDir {
		t.Errorf("Command = %v, %v", cmd.Env, err)
	}
}

func TestUploadsToTempDirs(t *testing.T) {
	t.Parallel()
	f, c := fake(t, headlesstest.Script{headlesstest.Serve()})
	s, err := c.Start(t.Context(), headless.WithConfigFS(configFS, ""), headless.WithFiles("", workFS), headless.WithFiles("", configFS))
	if err != nil {
		t.Fatal(err)
	}
	call := calls(t, f)[0]
	cfgDir, _ := call.Getenv("CLAUDE_CONFIG_DIR")
	for _, p := range []string{filepath.Join(cfgDir, "CLAUDE.md"), filepath.Join(call.Dir, "main.go")} {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("upload missing while claude runs: %v", err)
		}
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{cfgDir, call.Dir} {
		if _, err := os.Stat(p); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("temporary upload %s not removed: %v", p, err)
		}
	}
}

func TestUploadErrors(t *testing.T) {
	t.Parallel()
	_, c := fake(t, turn("ok"))
	root := t.TempDir()
	if err := os.Mkdir(filepath.Join(root, "taken"), 0o700); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		opts []headless.Option
		want error
		gone string // a path a failed start must have removed
	}{
		{"exists", []headless.Option{headless.WithFiles(filepath.Join(root, "taken"), workFS)}, fs.ErrExist, ""},
		{"relative", []headless.Option{headless.WithFiles("rel", workFS)}, fs.ErrInvalid, ""},
		{"no parent", []headless.Option{headless.WithFiles(filepath.Join(root, "a", "b"), workFS)}, fs.ErrNotExist, ""},
		{"later fails", []headless.Option{headless.WithFiles(filepath.Join(root, "first"), workFS), headless.WithFiles("", workFS), headless.WithFiles(filepath.Join(root, "taken"), workFS)}, fs.ErrExist, filepath.Join(root, "first")},
		{"nil config fs", []headless.Option{headless.WithConfigFS(nil, "")}, headless.ErrInvalidOption, ""},
		{"nil files fs", []headless.Option{headless.WithFiles("", nil)}, headless.ErrInvalidOption, ""},
		{"config dir conflict", []headless.Option{headless.WithConfigDir("/x"), headless.WithConfigFS(configFS, "")}, headless.ErrInvalidOption, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if _, err := c.Run(t.Context(), "hi", tt.opts...); !errors.Is(err, tt.want) {
				t.Fatalf("Run = %v, want %v", err, tt.want)
			}
			if tt.gone == "" {
				return
			}
			if _, err := os.Stat(tt.gone); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("upload of a failed start left behind: %v", err)
			}
		})
	}
	if _, err := c.Command(headless.WithFiles("", workFS)); !errors.Is(err, headless.ErrNoTarget) {
		t.Errorf("Command = %v, want ErrNoTarget", err)
	}
}
