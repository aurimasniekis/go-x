// Package structure enforces the repository layout rules: the manifest
// matches the go.mod files on disk, examples/ holds well-formed example
// modules, dependency tiers are respected, module
// dependencies are acyclic, no replace directives or go.work files are
// committed, and no module or package has a grab-bag name.
package structure

import (
	"bytes"
	"context"
	"fmt"
	"go/parser"
	"go/token"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/mod/modfile"
	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/aurimasniekis/go-x/scripts/internal/repo"
)

// versionHeading matches a release heading as release-please writes it,
// e.g. "## 0.1.0 (2026-12-12)" or "## [0.2.0](https://...) (2026-12-12)".
var versionHeading = regexp.MustCompile(`(?m)^#{1,3} \[?v?\d+\.\d+\.\d+`)

// checkChangelog requires a module's CHANGELOG.md to be empty until its first
// release. When the file has content but no version heading, release-please
// demotes that content and appends it after the first entry (a stray
// "## Changelog" at the end of the file), so a hand-written title breaks it.
func (c *checker) checkChangelog(name string) {
	data, err := os.ReadFile(filepath.Join(c.root, name, "CHANGELOG.md"))
	if err != nil || len(bytes.TrimSpace(data)) == 0 || versionHeading.Match(data) {
		return
	}
	c.addf("%s/CHANGELOG.md: must be empty until the first release (release-please writes the title and entries)", name)
}

// requiredFiles must exist in every library module.
func requiredFiles() []string { return []string{"go.mod", "doc.go", "README.md", "CHANGELOG.md"} }

// Check runs every structure rule against the repository at root and returns
// the problems found, sorted. A non-nil error means the check itself could
// not run.
func Check(ctx context.Context, root string) ([]string, error) {
	m, err := repo.Load(root)
	if err != nil {
		return nil, err
	}
	c := &checker{root: root, m: m, edges: map[string]map[string]bool{}}
	c.problems = append(c.problems, m.Validate()...)
	steps := []func(context.Context) error{
		c.checkModuleFiles,
		c.checkCommittedWorkspace,
		c.checkImports,
		c.checkExampleImports,
		c.checkRegistries,
	}
	for _, step := range steps {
		if err := step(ctx); err != nil {
			return nil, err
		}
	}
	c.checkCycles()
	slices.Sort(c.problems)
	return slices.Compact(c.problems), nil
}

type checker struct {
	root     string
	m        *repo.Manifest
	problems []string
	// edges is the module dependency graph: edges[a][b] means a depends on b
	// through an import or a go.mod requirement.
	edges map[string]map[string]bool
}

func (c *checker) addf(format string, args ...any) {
	c.problems = append(c.problems, fmt.Sprintf(format, args...))
}

func (c *checker) addEdge(from, to string) {
	if c.edges[from] == nil {
		c.edges[from] = map[string]bool{}
	}
	c.edges[from][to] = true
}

// checkModuleFiles compares the manifest with the go.mod files on disk and
// validates each go.mod.
func (c *checker) checkModuleFiles(context.Context) error {
	dirs, err := repo.ModuleDirs(c.root)
	if err != nil {
		return err
	}
	onDisk := make(map[string]bool, len(dirs))
	for _, dir := range dirs {
		onDisk[dir] = true
		_, isLib := c.m.Module(dir)
		switch {
		case dir == ".":
			c.addf("go.mod: the repository root must not be a module")
		case !isLib && !c.m.IsTooling(dir) && !repo.IsExample(dir):
			c.addf("%s/go.mod: module is not listed in %s (add it with `make new-module`, or list it under tooling)", dir, repo.ManifestFile)
		}
		f, err := repo.ReadModFile(filepath.Join(c.root, dir))
		if err != nil {
			c.addf("%s/go.mod: %v", dir, err)
			continue
		}
		if len(f.Replace) > 0 {
			c.addf("%s/go.mod: replace directives must not be committed (use the generated go.work for local development)", dir)
		}
		if repo.IsExample(dir) {
			c.checkExample(dir, f)
			continue
		}
		if !isLib {
			continue
		}
		if f.Module == nil || !c.m.IsModulePath(dir, f.Module.Mod.Path) {
			c.addf("%s/go.mod: module path must be %s (or %s/vN for major version N >= 2)", dir, c.m.ImportPath(dir), c.m.ImportPath(dir))
		}
		if f.Go == nil || f.Go.Version != c.m.Go {
			c.addf("%s/go.mod: go directive must be %s (the version in %s)", dir, c.m.Go, repo.ManifestFile)
		}
		if f.Toolchain != nil {
			c.addf("%s/go.mod: toolchain lines are not allowed in library modules", dir)
		}
		mod, _ := c.m.Module(dir)
		for _, req := range f.Require {
			sib, ok := c.m.SiblingOf(req.Mod.Path)
			if ok {
				// A retired module (no longer listed) is an ordinary
				// external dependency, not a node in the module graph.
				if _, listed := c.m.Module(sib); listed {
					c.addEdge(dir, sib)
				}
				continue
			}
			if mod.Tier == repo.Foundation {
				c.addf("%s/go.mod: foundation modules depend on the standard library only, but it requires %s", dir, req.Mod.Path)
			}
		}
	}
	for _, mod := range c.m.Modules {
		if !onDisk[mod.Name] {
			c.addf("%s: listed in %s but %s/go.mod does not exist", mod.Name, repo.ManifestFile, mod.Name)
			continue
		}
		for _, name := range requiredFiles() {
			if _, err := os.Stat(filepath.Join(c.root, mod.Name, name)); err != nil {
				c.addf("%s: missing %s", mod.Name, name)
			}
		}
		c.checkChangelog(mod.Name)
	}
	return nil
}

// checkExample validates the go.mod and files of the example module in dir
// (examples/<name>). Examples are consumers of the library modules: they sit
// outside the tiers and the module graph, are never released, and must
// require the go-x modules they use at released versions so that they build
// the way a user's project does.
func (c *checker) checkExample(dir string, f *modfile.File) {
	name := path.Base(dir)
	if !repo.ValidPackageName(name) || repo.IsForbiddenName(name) {
		c.addf("%s: example name %q must be one lowercase word matching [a-z][a-z0-9]* that says what it shows, not a grab-bag name", dir, name)
	}
	if want := c.m.Root + "/" + dir; f.Module == nil || f.Module.Mod.Path != want {
		c.addf("%s/go.mod: module path must be %s", dir, want)
	}
	if f.Go == nil || f.Go.Version != c.m.Go {
		c.addf("%s/go.mod: go directive must be %s (the version in %s)", dir, c.m.Go, repo.ManifestFile)
	}
	if f.Toolchain != nil {
		c.addf("%s/go.mod: toolchain lines are not allowed", dir)
	}
	for _, req := range f.Require {
		sib, ok := c.m.SiblingOf(req.Mod.Path)
		if !ok {
			continue
		}
		if _, listed := c.m.Module(sib); !listed {
			continue // a retired module is an ordinary dependency
		}
		if !semver.IsValid(req.Mod.Version) || module.IsPseudoVersion(req.Mod.Version) {
			c.addf("%s/go.mod: %s must be required at a released version, not %q (release it first, then `make bump-sibling DEP=%s MODULE=%s`)", dir, req.Mod.Path, req.Mod.Version, sib, dir)
		}
	}
	if _, err := os.Stat(filepath.Join(c.root, dir, "README.md")); err != nil {
		c.addf("%s: missing README.md (the docs site lists it under Examples)", dir)
	}
	if _, err := os.Stat(filepath.Join(c.root, dir, "CHANGELOG.md")); err == nil {
		c.addf("%s/CHANGELOG.md: examples are never released; remove it", dir)
	}
}

// checkExampleImports requires every go-x module an example imports to be
// a listed module that its go.mod requires at a tagged version, and bars
// examples from importing each other.
func (c *checker) checkExampleImports(context.Context) error {
	fset := token.NewFileSet()
	for _, dir := range c.m.Examples {
		files, err := repo.GoFiles(filepath.Join(c.root, dir))
		if err != nil {
			return err
		}
		for _, f := range files {
			file, err := parser.ParseFile(fset, f.Abs, nil, parser.ImportsOnly)
			if err != nil {
				c.addf("%s/%s: %v", dir, f.Rel, err)
				continue
			}
			for _, imp := range file.Imports {
				p, err := strconv.Unquote(imp.Path.Value)
				if err != nil {
					continue
				}
				sib, ok := c.m.SiblingOf(p)
				if !ok {
					continue
				}
				if _, listed := c.m.Module(sib); !listed && !c.requiresTagged(dir, p) {
					c.addf("%s/%s: imports %s, which is not a module listed in %s", dir, f.Rel, p, repo.ManifestFile)
				}
			}
		}
	}
	return nil
}

// checkCommittedWorkspace fails when go.work or go.work.sum is tracked.
func (c *checker) checkCommittedWorkspace(ctx context.Context) error {
	out, err := repo.Git(ctx, c.root, "ls-files", "--", "go.work", "go.work.sum", "**/go.work", "**/go.work.sum")
	if err != nil {
		return err
	}
	for _, f := range repo.Lines(out) {
		c.addf("%s: workspace files must not be committed (it is generated by `make work`)", f)
	}
	return nil
}

// checkImports parses every library source file and enforces package and
// directory naming plus the tier import rules.
func (c *checker) checkImports(context.Context) error {
	fset := token.NewFileSet()
	for _, mod := range c.m.Modules {
		dir := filepath.Join(c.root, mod.Name)
		if _, err := os.Stat(dir); err != nil {
			continue // reported by checkModuleFiles
		}
		files, err := repo.GoFiles(dir)
		if err != nil {
			return err
		}
		for _, f := range files {
			c.checkDirNames(mod.Name, f.Rel)
			file, err := parser.ParseFile(fset, f.Abs, nil, parser.ImportsOnly)
			if err != nil {
				c.addf("%s/%s: %v", mod.Name, f.Rel, err)
				continue
			}
			pkg := strings.TrimSuffix(file.Name.Name, "_test")
			if repo.IsForbiddenName(pkg) {
				c.addf("%s/%s: package name %q is forbidden; name it after what it provides", mod.Name, f.Rel, pkg)
			}
			for _, imp := range file.Imports {
				p, err := strconv.Unquote(imp.Path.Value)
				if err != nil {
					continue
				}
				c.checkImport(mod, f.Rel, p)
			}
		}
	}
	return nil
}

func (c *checker) checkDirNames(module, rel string) {
	for elem := range strings.SplitSeq(path.Dir(rel), "/") {
		if repo.IsForbiddenName(elem) {
			c.addf("%s/%s: directory name %q is forbidden; name it after what it provides", module, path.Dir(rel), elem)
		}
	}
}

func (c *checker) checkImport(mod repo.Module, file, importPath string) {
	sib, ok := c.m.SiblingOf(importPath)
	if !ok || sib == mod.Name {
		return
	}
	other, known := c.m.Module(sib)
	if !known {
		if c.requiresTagged(mod.Name, importPath) {
			return // retired module consumed as an external dependency
		}
		c.addf("%s/%s: imports %s, which is not a module listed in %s", mod.Name, file, importPath, repo.ManifestFile)
		return
	}
	c.addEdge(mod.Name, sib)
	switch {
	case mod.Tier == repo.Foundation && other.Tier == repo.Feature:
		c.addf("%s/%s: foundation module imports feature module %s", mod.Name, file, sib)
	case mod.Tier == repo.Feature && other.Tier == repo.Feature && !slices.Contains(mod.Allow, sib):
		c.addf("%s/%s: feature module imports feature module %s without an allowance (add %q to its \"allow\" list in %s and justify it in the PR)", mod.Name, file, sib, sib, repo.ManifestFile)
	}
}

// requiresTagged reports whether the go.mod of the module in dir requires the
// module providing importPath at a tagged (non-pseudo) version. It is how a
// retired go-x module, one removed from the manifest, is still accepted as
// an import: it is then just a released external dependency.
func (c *checker) requiresTagged(dir, importPath string) bool {
	f, err := repo.ReadModFile(filepath.Join(c.root, dir))
	if err != nil {
		return false
	}
	for _, req := range f.Require {
		p := req.Mod.Path
		if (importPath == p || strings.HasPrefix(importPath, p+"/")) &&
			semver.IsValid(req.Mod.Version) && !module.IsPseudoVersion(req.Mod.Version) {
			return true
		}
	}
	return false
}

// checkCycles reports every dependency cycle between library modules.
func (c *checker) checkCycles() {
	const (
		unvisited = iota
		visiting
		done
	)
	state := map[string]int{}
	var stack []string
	var visit func(n string)
	visit = func(n string) {
		state[n] = visiting
		stack = append(stack, n)
		for _, next := range sortedKeys(c.edges[n]) {
			switch state[next] {
			case visiting:
				i := slices.Index(stack, next)
				cycle := append(slices.Clone(stack[i:]), next)
				c.addf("dependency cycle between modules: %s", strings.Join(cycle, " -> "))
			case unvisited:
				visit(next)
			}
		}
		stack = stack[:len(stack)-1]
		state[n] = done
	}
	for _, name := range sortedKeys(c.edges) {
		if state[name] == unvisited {
			visit(name)
		}
	}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
