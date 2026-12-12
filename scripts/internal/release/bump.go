package release

import (
	"context"
	"fmt"
	"path/filepath"
	"slices"

	"github.com/aurimasniekis/go-x/scripts/internal/repo"
)

// BumpSibling updates the requirement on sibling module dep to version (or
// its latest release when version is empty) in each of modules, or in
// every module that requires dep when modules is empty. It runs `go get`
// and `go mod tidy` with GOWORK=off, so the version must already be
// published. It returns the modules it updated.
func BumpSibling(ctx context.Context, root string, m *repo.Manifest, dep, version string, modules []string) ([]string, error) {
	if _, ok := m.Module(dep); !ok {
		return nil, fmt.Errorf("unknown module %q", dep)
	}
	if version == "" {
		latest, err := LatestTag(ctx, root, dep)
		if err != nil {
			return nil, err
		}
		if latest == "" {
			return nil, fmt.Errorf("%s has no release yet; release it first", dep)
		}
		version = latest
	}
	version, err := NormalizeVersion(version)
	if err != nil {
		return nil, err
	}
	if len(modules) == 0 {
		deps, err := repo.SiblingRequires(root, m)
		if err != nil {
			return nil, err
		}
		for name, ds := range deps {
			if slices.Contains(ds, dep) {
				modules = append(modules, name)
			}
		}
		slices.Sort(modules)
	}
	target := ImportPath(m, dep, version) + "@" + version
	env := []string{"GOWORK=off"}
	for _, name := range modules {
		if name == dep {
			return nil, fmt.Errorf("module %s cannot require itself", name)
		}
		dir := filepath.Join(root, name)
		if _, err := repo.Run(ctx, dir, env, "go", "get", target); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if _, err := repo.Run(ctx, dir, env, "go", "mod", "tidy"); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	return modules, nil
}
