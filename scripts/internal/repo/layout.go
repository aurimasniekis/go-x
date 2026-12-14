package repo

import (
	"bytes"
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/mod/modfile"
)

// skipDir reports whether a directory is never searched for modules or
// sources: VCS and tool state, build output, test data and the directories
// the go command itself ignores (names starting with "." or "_").
func skipDir(rel, name string) bool {
	if rel == "." {
		return false
	}
	if strings.HasPrefix(name, ".") || strings.HasPrefix(name, "_") {
		return true
	}
	switch name {
	case "testdata", "node_modules", "vendor":
		return true
	}
	return rel == "docs/public" || rel == "docs/resources"
}

// ModuleDirs returns the slash-separated directories, relative to root, of
// every go.mod file in the repository, sorted.
func ModuleDirs(root string) ([]string, error) {
	var dirs []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if skipDir(rel, d.Name()) {
				return filepath.SkipDir
			}
			return nil
		}
		if d.Name() == "go.mod" {
			dirs = append(dirs, filepath.ToSlash(filepath.Dir(rel)))
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk %s: %w", root, err)
	}
	slices.Sort(dirs)
	return dirs, nil
}

// SourceFile is a Go source file inside a module.
type SourceFile struct {
	// Rel is the slash-separated path relative to the module directory.
	Rel string
	// Abs is the absolute path on disk.
	Abs string
}

// GoFiles returns the Go source files of the module in dir, excluding
// nested modules, testdata and ignored directories.
func GoFiles(dir string) ([]SourceFile, error) {
	var files []SourceFile
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			if skipDir(rel, d.Name()) {
				return filepath.SkipDir
			}
			if rel != "." {
				if _, err := os.Stat(filepath.Join(p, "go.mod")); err == nil {
					return filepath.SkipDir // nested module
				}
			}
			return nil
		}
		if strings.HasSuffix(d.Name(), ".go") {
			files = append(files, SourceFile{Rel: rel, Abs: p})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("walk %s: %w", dir, err)
	}
	return files, nil
}

// ReadModFile parses the go.mod file in dir.
func ReadModFile(dir string) (*modfile.File, error) {
	p := filepath.Join(dir, "go.mod")
	data, err := os.ReadFile(p)
	if err != nil {
		return nil, fmt.Errorf("read go.mod: %w", err)
	}
	f, err := modfile.Parse(p, data, nil)
	if err != nil {
		return nil, fmt.Errorf("parse go.mod: %w", err)
	}
	return f, nil
}

// SiblingRequires returns, for every library module and example, the names
// of the listed sibling library modules its go.mod requires.
func SiblingRequires(root string, m *Manifest) (map[string][]string, error) {
	deps := make(map[string][]string, len(m.Modules)+len(m.Examples))
	for _, mod := range m.AllNames() {
		f, err := ReadModFile(filepath.Join(root, mod))
		if err != nil {
			return nil, fmt.Errorf("module %s: %w", mod, err)
		}
		for _, req := range f.Require {
			// Unlisted (retired) go-x modules are external dependencies.
			name, ok := m.SiblingOf(req.Mod.Path)
			if _, listed := m.Module(name); ok && listed && name != mod {
				deps[mod] = append(deps[mod], name)
			}
		}
	}
	return deps, nil
}

// Git runs git in dir and returns its trimmed standard output.
func Git(ctx context.Context, dir string, args ...string) (string, error) {
	return Run(ctx, dir, nil, "git", args...)
}

// Run runs a command in dir with extra environment variables and returns its
// trimmed standard output. On failure the error includes standard error.
func Run(ctx context.Context, dir string, env []string, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Dir = dir
	if env != nil {
		cmd.Env = append(os.Environ(), env...)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		// Some commands (go mod download -json) report failures on stdout,
		// so it is returned with the error.
		return strings.TrimSpace(stdout.String()), fmt.Errorf("%s %s: %w: %s", name, strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(stdout.String()), nil
}

// Lines splits command output into non-empty lines.
func Lines(s string) []string {
	var out []string
	for line := range strings.SplitSeq(s, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			out = append(out, line)
		}
	}
	return out
}
