package settings_test

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/aurimasniekis/go-x/codex/settings"
)

func render(t *testing.T, p settings.Profile, h string) settings.Bundle {
	t.Helper()
	b, err := settings.Render(p, settings.Layout{Home: h})
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func exists(root, rel string) bool {
	_, err := os.Lstat(filepath.Join(root, rel))
	return err == nil
}

func TestApplyWritesModes(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	b := render(t, settings.Profile{
		Auth:   settings.Auth{APIKey: "sk-x"},
		Skills: []settings.Skill{{Name: "s", Description: "d", Files: map[string][]byte{"run.sh": []byte("x")}, Executable: []string{"run.sh"}}},
	}, root)
	if err := settings.Apply(t.Context(), root, b); err != nil {
		t.Fatal(err)
	}
	for rel, mode := range map[string]fs.FileMode{
		"auth.json": 0o600, "skills/s/SKILL.md": 0o644, "skills/s/run.sh": 0o755, "launch/manifest.json": 0o600,
	} {
		fi, err := os.Stat(filepath.Join(root, rel))
		if err != nil {
			t.Fatal(err)
		}
		if fi.Mode().Perm() != mode {
			t.Errorf("%s mode = %v, want %v", rel, fi.Mode().Perm(), mode)
		}
	}
	if exists(root, "skills/s/run.sh.tmp") {
		t.Error("temporary file left behind")
	}
	// Idempotent.
	if err := settings.Apply(t.Context(), root, b); err != nil {
		t.Fatal(err)
	}
}

func TestApplyLeavesNeighbourTmpFilesAlone(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "auth.json.tmp"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	b := render(t, settings.Profile{Auth: settings.Auth{APIKey: "sk-x"}}, root)
	if err := settings.Apply(t.Context(), root, b); err != nil {
		t.Fatal(err)
	}
	got, err := os.ReadFile(filepath.Join(root, "auth.json.tmp"))
	if err != nil || string(got) != "mine" {
		t.Fatalf("neighbor file = %q, %v", got, err)
	}
}

func TestApplyModeIgnoresExistingPermissions(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "auth.json"), []byte("old"), 0o666); err != nil { //nolint:gosec // the test needs a permissive file to prove Apply resets the mode
		t.Fatal(err)
	}
	b := render(t, settings.Profile{Auth: settings.Auth{APIKey: "k"}}, root)
	if err := settings.Apply(t.Context(), root, b); err != nil {
		t.Fatal(err)
	}
	fi, err := os.Stat(filepath.Join(root, "auth.json"))
	if err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("auth.json mode = %v, %v", fi.Mode().Perm(), err)
	}
}

func TestApplyRemovesStaleOwnedFilesOnly(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	ctx := t.Context()
	first := render(t, settings.Profile{
		Auth:   settings.Auth{APIKey: "k"},
		Skills: []settings.Skill{{Name: "old", Description: "d"}, {Name: "keep", Description: "d"}},
	}, root)
	if err := settings.Apply(ctx, root, first); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "config.toml"), []byte("mine"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "shell_snapshots"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "shell_snapshots", "s.sh"), []byte("env"), 0o600); err != nil {
		t.Fatal(err)
	}
	second := render(t, settings.Profile{Skills: []settings.Skill{{Name: "keep", Description: "d"}}}, root)
	if err := settings.Apply(ctx, root, second); err != nil {
		t.Fatal(err)
	}
	for rel, want := range map[string]bool{
		"auth.json": false, "skills/old/SKILL.md": false, "skills/old": false,
		"skills/keep/SKILL.md": true, "config.toml": true, "shell_snapshots": false,
	} {
		if got := exists(root, rel); got != want {
			t.Errorf("%s exists = %v, want %v", rel, got, want)
		}
	}
	// Owning nothing removes the manifest.
	if err := settings.Apply(ctx, root, render(t, settings.Profile{}, root)); err != nil {
		t.Fatal(err)
	}
	if exists(root, "launch") || exists(root, "skills") || !exists(root, "config.toml") {
		t.Error("empty bundle did not clean up exactly what was owned")
	}
	// And into a fresh directory it writes nothing.
	fresh := t.TempDir()
	if err := settings.Apply(ctx, fresh, render(t, settings.Profile{}, fresh)); err != nil {
		t.Fatal(err)
	}
	if exists(fresh, "launch") {
		t.Error("manifest written for an empty bundle")
	}
}

func TestApplyClearRemovesUnownedLogin(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	for _, n := range []string{"auth.json", "auth.lock", "keep.txt"} {
		if err := os.WriteFile(filepath.Join(root, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	b := render(t, settings.Profile{Auth: settings.Auth{Clear: true}}, root)
	if err := settings.Apply(t.Context(), root, b); err != nil {
		t.Fatal(err)
	}
	if exists(root, "auth.json") || exists(root, "auth.lock") || !exists(root, "keep.txt") {
		t.Error("Clear removed the wrong files")
	}
}

func TestApplyErrors(t *testing.T) {
	t.Parallel()
	t.Run("relative root", func(t *testing.T) {
		t.Parallel()
		err := settings.Apply(t.Context(), "rel", settings.Bundle{})
		if !errors.Is(err, settings.ErrPath) {
			t.Fatalf("error = %v, want ErrPath", err)
		}
	})
	t.Run("canceled", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		root := t.TempDir()
		if err := settings.Apply(ctx, root, render(t, settings.Profile{Auth: settings.Auth{APIKey: "k"}}, root)); !errors.Is(err, context.Canceled) {
			t.Fatalf("error = %v, want context.Canceled", err)
		}
	})
	t.Run("corrupt manifest", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		if err := os.MkdirAll(filepath.Join(root, "launch"), 0o700); err != nil {
			t.Fatal(err)
		}
		for _, content := range []string{"nope", `{"version":2}`, `{"version":1,"files":["../x"]}`} {
			if err := os.WriteFile(filepath.Join(root, "launch", "manifest.json"), []byte(content), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := settings.Apply(t.Context(), root, render(t, settings.Profile{}, root)); !errors.Is(err, settings.ErrManifest) {
				t.Errorf("%s: error = %v, want ErrManifest", content, err)
			}
		}
	})
	t.Run("symlink out of root", func(t *testing.T) {
		t.Parallel()
		root, outside := t.TempDir(), t.TempDir()
		if err := os.Symlink(outside, filepath.Join(root, "skills")); err != nil {
			t.Fatal(err)
		}
		b := render(t, settings.Profile{Skills: []settings.Skill{{Name: "s", Description: "d"}}}, root)
		if err := settings.Apply(t.Context(), root, b); !errors.Is(err, settings.ErrPath) {
			t.Fatalf("error = %v, want ErrPath", err)
		}
		if exists(outside, "s") {
			t.Error("wrote through the link")
		}
	})
	t.Run("file where directory needed", func(t *testing.T) {
		t.Parallel()
		root := t.TempDir()
		if err := os.WriteFile(filepath.Join(root, "skills"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		b := render(t, settings.Profile{Skills: []settings.Skill{{Name: "s", Description: "d"}}}, root)
		if err := settings.Apply(t.Context(), root, b); err == nil {
			t.Fatal("want an error")
		}
	})
	t.Run("root is a file", func(t *testing.T) {
		t.Parallel()
		root := filepath.Join(t.TempDir(), "f")
		if err := os.WriteFile(root, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := settings.Apply(t.Context(), root, settings.Bundle{}); err == nil {
			t.Fatal("want an error")
		}
	})
}
