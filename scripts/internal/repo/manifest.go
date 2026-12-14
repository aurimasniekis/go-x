// Package repo describes the layout of the go-x repository: the module
// manifest (modules.json), the library and tooling modules it lists, and
// small helpers for reading go.mod files and running git.
package repo

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"go/version"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// ManifestFile is the name of the manifest file at the repository root.
const ManifestFile = "modules.json"

// Tier is the dependency tier of a library module.
type Tier string

// The dependency tiers. Foundation modules depend on the standard library
// (and other foundation modules) only; feature modules may also depend on
// foundation modules and on carefully chosen third-party libraries.
const (
	Foundation Tier = "foundation"
	Feature    Tier = "feature"
)

// Valid reports whether t is a known tier.
func (t Tier) Valid() bool { return t == Foundation || t == Feature }

// Module is one library module listed in the manifest.
type Module struct {
	// Name is the module directory and the last element of its import path.
	Name string `json:"name"`
	// Tier is the dependency tier.
	Tier Tier `json:"tier"`
	// Description is a one-line summary used in the README and docs.
	Description string `json:"description"`
	// Allow lists the feature modules this feature module may import.
	// Each entry needs a justification in the pull request that adds it.
	Allow []string `json:"allow,omitempty"`
	// Owners overrides the manifest's default code owners for this module.
	Owners []string `json:"owners,omitempty"`
}

// Manifest is the parsed modules.json.
type Manifest struct {
	// Root is the common import path prefix, e.g. github.com/owner/go-x.
	Root string `json:"root"`
	// Go is the go directive every library module declares, e.g. 1.27.0.
	Go string `json:"go"`
	// Owners are the default code owners (@user or @org/team) of every
	// module, written to .github/CODEOWNERS.
	Owners []string `json:"owners"`
	// Modules are the library modules, sorted by name.
	Modules []Module `json:"modules"`
	// Tooling lists slash-separated directories (path.Match patterns) that
	// hold non-library modules: never released, exempt from tier rules.
	Tooling []string `json:"tooling"`

	// Examples lists the example modules found under examples/ by Load, as
	// slash-separated directories (examples/hello), sorted. They are not
	// part of the manifest file: an example exists because its directory
	// does. Examples are consumers, never released, never listed in Modules.
	Examples []string `json:"-"`

	// paths holds module paths read from go.mod by ResolvePaths, which
	// differ from Root/name for major versions 2 and up (name/v2).
	paths map[string]string
}

// ErrNoManifest is returned by FindRoot when no manifest is found.
var ErrNoManifest = errors.New("modules.json not found in any parent directory")

// FindRoot returns the nearest directory at or above dir that contains the
// manifest file.
func FindRoot(dir string) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", fmt.Errorf("find root: %w", err)
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, ManifestFile)); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", ErrNoManifest
		}
		dir = parent
	}
}

// Load reads and decodes the manifest in root. It rejects unknown fields so
// typos fail loudly; semantic validation is done by Validate.
func Load(root string) (*Manifest, error) {
	data, err := os.ReadFile(filepath.Join(root, ManifestFile))
	if err != nil {
		return nil, fmt.Errorf("read manifest: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var m Manifest
	if err := dec.Decode(&m); err != nil {
		return nil, fmt.Errorf("decode %s: %w", ManifestFile, err)
	}
	if m.Modules == nil {
		m.Modules = []Module{}
	}
	if m.Examples, err = findExamples(root); err != nil {
		return nil, err
	}
	return &m, nil
}

// ExamplesDir is the top-level directory of runnable example projects. Each
// example is its own Go module at ExamplesDir/<name>.
const ExamplesDir = "examples"

// findExamples returns the directories examples/<name> that hold a go.mod.
func findExamples(root string) ([]string, error) {
	entries, err := os.ReadDir(filepath.Join(root, ExamplesDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", ExamplesDir, err)
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() || skipDir(ExamplesDir+"/"+e.Name(), e.Name()) {
			continue
		}
		if _, err := os.Stat(filepath.Join(root, ExamplesDir, e.Name(), "go.mod")); err == nil {
			out = append(out, ExamplesDir+"/"+e.Name())
		}
	}
	slices.Sort(out)
	return out, nil
}

// IsExample reports whether dir, a slash-separated path relative to the
// repository root, is a direct child of examples/ (not necessarily one that
// exists yet): the place a single example module lives.
func IsExample(dir string) bool {
	name, ok := strings.CutPrefix(dir, ExamplesDir+"/")
	return ok && name != "" && !strings.Contains(name, "/")
}

// ExampleOf returns the example module that contains rel, a slash-separated
// path relative to the repository root.
func (m *Manifest) ExampleOf(rel string) (string, bool) {
	for _, ex := range m.Examples {
		if rel == ex || strings.HasPrefix(rel, ex+"/") {
			return ex, true
		}
	}
	return "", false
}

// AllNames returns the library module names followed by the example
// modules, the set that build, vet, lint and test targets cover.
func (m *Manifest) AllNames() []string {
	return append(m.Names(), m.Examples...)
}

// Save writes the manifest to root with modules sorted by name.
func (m *Manifest) Save(root string) error {
	slices.SortFunc(m.Modules, func(a, b Module) int { return strings.Compare(a.Name, b.Name) })
	data, err := json.MarshalIndent(m, "", "  ")
	if err != nil {
		return fmt.Errorf("encode manifest: %w", err)
	}
	data = append(data, '\n')
	if err := os.WriteFile(filepath.Join(root, ManifestFile), data, 0o644); err != nil { //nolint:gosec // G306: a committed source file, world-readable by design.
		return fmt.Errorf("write manifest: %w", err)
	}
	return nil
}

// Names returns the module names in manifest order.
func (m *Manifest) Names() []string {
	names := make([]string, len(m.Modules))
	for i, mod := range m.Modules {
		names[i] = mod.Name
	}
	return names
}

// Module returns the module with the given name.
func (m *Manifest) Module(name string) (Module, bool) {
	for _, mod := range m.Modules {
		if mod.Name == name {
			return mod, true
		}
	}
	return Module{}, false
}

// ImportPath returns the module path of the named module: the path from
// its go.mod if ResolvePaths has read it, otherwise Root/name.
func (m *Manifest) ImportPath(name string) string {
	if p, ok := m.paths[name]; ok {
		return p
	}
	return m.Root + "/" + name
}

// ResolvePaths reads the module path of every library module from its
// go.mod, so ImportPath reflects major version suffixes. Modules without a
// readable go.mod keep the default path.
func (m *Manifest) ResolvePaths(root string) {
	m.paths = make(map[string]string, len(m.Modules))
	for _, mod := range m.Modules {
		f, err := ReadModFile(filepath.Join(root, mod.Name))
		if err == nil && f.Module != nil {
			m.paths[mod.Name] = f.Module.Mod.Path
		}
	}
}

// IsModulePath reports whether p is a valid module path for the named
// module: Root/name, or Root/name/vN for a major version N >= 2.
func (m *Manifest) IsModulePath(name, p string) bool {
	rest, ok := strings.CutPrefix(p, m.Root+"/"+name)
	if !ok {
		return false
	}
	if rest == "" {
		return true
	}
	n, err := strconv.Atoi(strings.TrimPrefix(rest, "/v"))
	return strings.HasPrefix(rest, "/v") && err == nil && n >= 2 && rest == "/v"+strconv.Itoa(n)
}

// SiblingOf reports which library module an import path belongs to, if any.
// Major version suffixes are part of the path (name/v2), so the module name
// is the first element after the root.
// The result is the longest listed module whose path prefixes importPath;
// when no listed module matches, it is the first path element after the
// root (an unknown sibling, which callers report).
func (m *Manifest) SiblingOf(importPath string) (string, bool) {
	rest, ok := strings.CutPrefix(importPath, m.Root+"/")
	if !ok {
		return "", false
	}
	if name, ok := m.ModuleOf(rest); ok {
		return name, true
	}
	name, _, _ := strings.Cut(rest, "/")
	return name, true
}

// ModuleOf returns the listed module that contains rel, a slash-separated
// path relative to the repository root (a file, a directory or an import
// path suffix): the longest module name equal to rel or a prefix of it
// followed by a slash.
func (m *Manifest) ModuleOf(rel string) (string, bool) {
	best := ""
	for _, mod := range m.Modules {
		if (rel == mod.Name || strings.HasPrefix(rel, mod.Name+"/")) && len(mod.Name) > len(best) {
			best = mod.Name
		}
	}
	return best, best != ""
}

// IsTooling reports whether the slash-separated directory dir is listed as
// a tooling module.
func (m *Manifest) IsTooling(dir string) bool {
	for _, pattern := range m.Tooling {
		if ok, _ := path.Match(pattern, dir); ok {
			return true
		}
	}
	return false
}

// OwnersOf returns the code owners of the named module.
func (m *Manifest) OwnersOf(mod Module) []string {
	if len(mod.Owners) > 0 {
		return mod.Owners
	}
	return m.Owners
}

// GitHubURL returns the https URL of the repository on GitHub, derived from
// the root import path.
func (m *Manifest) GitHubURL() string { return "https://" + m.Root }

// GitHubRepo returns the owner/name of the repository on GitHub.
func (m *Manifest) GitHubRepo() string {
	return strings.TrimPrefix(m.Root, "github.com/")
}

// Validate reports semantic problems with the manifest itself.
func (m *Manifest) Validate() []string {
	var problems []string
	if m.Root == "" {
		problems = append(problems, "manifest: root is empty")
	}
	if !version.IsValid("go" + m.Go) {
		problems = append(problems, fmt.Sprintf("manifest: go %q is not a valid Go version", m.Go))
	}
	if len(m.Owners) == 0 {
		problems = append(problems, "manifest: owners is empty")
	}
	for _, o := range m.Owners {
		if !strings.HasPrefix(o, "@") {
			problems = append(problems, fmt.Sprintf("manifest: owner %q must start with @", o))
		}
	}
	seen := make(map[string]bool, len(m.Modules))
	for i, mod := range m.Modules {
		switch {
		case mod.Name == ExamplesDir || strings.HasPrefix(mod.Name, ExamplesDir+"/"):
			problems = append(problems, fmt.Sprintf("manifest: module name %q is reserved: %s/ holds example projects, not libraries", mod.Name, ExamplesDir))
		case !ValidName(mod.Name):
			problems = append(problems, fmt.Sprintf("manifest: module name %q must be lowercase path segments matching [a-z][a-z0-9]* (e.g. ulid, claude/headless), none of the form vN", mod.Name))
		case IsForbiddenName(mod.Name):
			problems = append(problems, fmt.Sprintf("manifest: module name %q is forbidden; name it after what it provides", mod.Name))
		case seen[mod.Name]:
			problems = append(problems, fmt.Sprintf("manifest: module %q is listed twice", mod.Name))
		}
		seen[mod.Name] = true
		if i > 0 && m.Modules[i-1].Name > mod.Name {
			problems = append(problems, fmt.Sprintf("manifest: modules must be sorted by name (%q before %q)", m.Modules[i-1].Name, mod.Name))
		}
		if !mod.Tier.Valid() {
			problems = append(problems, fmt.Sprintf("manifest: module %q has unknown tier %q", mod.Name, mod.Tier))
		}
		if strings.TrimSpace(mod.Description) == "" {
			problems = append(problems, fmt.Sprintf("manifest: module %q has no description", mod.Name))
		}
		for _, o := range mod.Owners {
			if !strings.HasPrefix(o, "@") {
				problems = append(problems, fmt.Sprintf("manifest: module %q owner %q must start with @", mod.Name, o))
			}
		}
		if mod.Tier == Foundation && len(mod.Allow) > 0 {
			problems = append(problems, fmt.Sprintf("manifest: foundation module %q cannot allow feature imports", mod.Name))
		}
	}
	for _, mod := range m.Modules {
		for _, other := range m.Modules {
			if strings.HasPrefix(mod.Name, other.Name+"/") {
				problems = append(problems, fmt.Sprintf("manifest: module %q is inside module %q; modules must not contain other modules", mod.Name, other.Name))
			}
		}
	}
	for _, mod := range m.Modules {
		for _, dep := range mod.Allow {
			other, ok := m.Module(dep)
			switch {
			case !ok:
				problems = append(problems, fmt.Sprintf("manifest: module %q allows unknown module %q", mod.Name, dep))
			case other.Tier != Feature:
				problems = append(problems, fmt.Sprintf("manifest: module %q allows %q, which is not a feature module (no allowance needed)", mod.Name, dep))
			case dep == mod.Name:
				problems = append(problems, fmt.Sprintf("manifest: module %q allows itself", mod.Name))
			}
		}
	}
	return problems
}

// ValidName reports whether s is a valid module name: one or more
// slash-separated segments (ulid, claude/headless), each a valid package
// name (see ValidPackageName) and none of the form vN, which would be
// mistaken for a major version suffix.
func ValidName(s string) bool {
	if s == "" || len(s) > 100 {
		return false
	}
	for seg := range strings.SplitSeq(s, "/") {
		if !ValidPackageName(seg) || isMajorSuffix(seg) {
			return false
		}
	}
	return true
}

// ValidPackageName reports whether s is a valid package name: a lowercase
// letter followed by lowercase letters and digits.
func ValidPackageName(s string) bool {
	if s == "" || len(s) > 64 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') {
			return false
		}
	}
	return true
}

// isMajorSuffix reports whether seg looks like a module major version
// suffix: v followed by digits.
func isMajorSuffix(seg string) bool {
	if len(seg) < 2 || seg[0] != 'v' {
		return false
	}
	_, err := strconv.Atoi(seg[1:])
	return err == nil
}

// PackageName returns the package name of the named module: its last path
// segment (claude/headless has package headless).
func PackageName(name string) string { return path.Base(name) }

// IsForbiddenName reports whether s, a module name, package name or
// directory, has a grab-bag segment that says nothing about what it
// provides.
func IsForbiddenName(s string) bool {
	for seg := range strings.SplitSeq(s, "/") {
		switch seg {
		case "common", "util", "utils", "helpers", "shared", "misc", "base":
			return true
		}
	}
	return false
}
