// Package changed works out which library modules and examples a change
// affects: the modules whose files changed, every module or example that
// depends on them, and everything when shared configuration changed.
package changed

import (
	"context"
	"path"
	"slices"
	"strings"

	"github.com/aurimasniekis/go-x/scripts/internal/repo"
)

// IsShared reports whether a change to file (slash-separated, relative to
// the repository root) can affect how every module is built or checked.
func IsShared(file string) bool {
	switch file {
	case ".golangci.yml", "Makefile", repo.ManifestFile, ".github/workflows/ci.yml":
		return true
	}
	return strings.HasPrefix(file, "scripts/") || strings.HasPrefix(file, ".github/actions/")
}

// Select returns the sorted names of modules and examples (examples/<name>)
// affected by the changed files, expanded with every transitive reverse
// dependency. deps maps a module or example to the sibling modules it
// depends on.
func Select(m *repo.Manifest, deps map[string][]string, files []string) []string {
	affected := map[string]bool{}
	for _, f := range files {
		if IsShared(f) {
			return m.AllNames()
		}
		if name, ok := m.ModuleOf(path.Clean(f)); ok {
			affected[name] = true
		} else if ex, ok := m.ExampleOf(path.Clean(f)); ok {
			affected[ex] = true
		}
	}
	reverse := map[string][]string{}
	for mod, ds := range deps {
		for _, d := range ds {
			reverse[d] = append(reverse[d], mod)
		}
	}
	queue := make([]string, 0, len(affected))
	for name := range affected {
		queue = append(queue, name)
	}
	for len(queue) > 0 {
		name := queue[0]
		queue = queue[1:]
		for _, dependent := range reverse[name] {
			if !affected[dependent] {
				affected[dependent] = true
				queue = append(queue, dependent)
			}
		}
	}
	out := make([]string, 0, len(affected))
	for name := range affected {
		out = append(out, name)
	}
	slices.Sort(out)
	return out
}

// Files returns the files changed between base and head. When base is empty,
// all zeros (a new branch push) or not an ancestor that git knows about, ok
// is false and the caller should treat every module as changed.
func Files(ctx context.Context, root, base, head string) (files []string, ok bool, err error) {
	if base == "" || strings.Trim(base, "0") == "" {
		return nil, false, nil
	}
	mergeBase, err := repo.Git(ctx, root, "merge-base", base, head)
	if err != nil {
		return nil, false, nil //nolint:nilerr // An unknown base (shallow clone, force push) means "check everything", not failure.
	}
	out, err := repo.Git(ctx, root, "diff", "--name-only", "--no-renames", mergeBase, head)
	if err != nil {
		return nil, false, err
	}
	return repo.Lines(out), true, nil
}

// Modules returns the modules and examples affected by the changes between
// base and head.
func Modules(ctx context.Context, root, base, head string) ([]string, error) {
	m, err := repo.Load(root)
	if err != nil {
		return nil, err
	}
	files, ok, err := Files(ctx, root, base, head)
	if err != nil {
		return nil, err
	}
	if !ok {
		return m.AllNames(), nil
	}
	deps, err := repo.SiblingRequires(root, m)
	if err != nil {
		return nil, err
	}
	return Select(m, deps, files), nil
}
