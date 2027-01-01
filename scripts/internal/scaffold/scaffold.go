// Package scaffold creates a new library module from templates and
// registers it in the manifest, from which every other registry (README
// table, docs pages, release-please config, CODEOWNERS) is regenerated.
package scaffold

import (
	"bytes"
	"embed"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"text/template"

	"github.com/aurimasniekis/go-x/scripts/internal/gen"
	"github.com/aurimasniekis/go-x/scripts/internal/repo"
)

//go:embed templates/*.tmpl
var templates embed.FS

// Options describes the module to create.
type Options struct {
	Name        string
	Tier        repo.Tier
	Description string
}

// data is what the templates see.
type data struct {
	Name        string
	Package     string
	ImportPath  string
	Go          string
	Description string
	DocSentence string
}

// Validate checks the options against the manifest.
func (o Options) Validate(m *repo.Manifest) error {
	var problems []string
	switch {
	case !repo.ValidName(o.Name):
		problems = append(problems, fmt.Sprintf("name %q must be lowercase path segments matching [a-z][a-z0-9]* (e.g. ulid, claude/headless; the package name is the last segment, or the parent's for a core segment)", o.Name))
	case repo.IsForbiddenName(o.Name):
		problems = append(problems, fmt.Sprintf("name %q is forbidden: name the module after what it provides", o.Name))
	}
	if _, exists := m.Module(o.Name); exists {
		problems = append(problems, fmt.Sprintf("module %q already exists", o.Name))
	} else if outer, ok := m.ModuleOf(o.Name); ok {
		problems = append(problems, fmt.Sprintf("module %q would be inside module %q; modules must not contain other modules", o.Name, outer))
	}
	for _, mod := range m.Modules {
		if strings.HasPrefix(mod.Name, o.Name+"/") {
			problems = append(problems, fmt.Sprintf("module %q would contain module %q; modules must not contain other modules", o.Name, mod.Name))
		}
	}
	if !o.Tier.Valid() {
		problems = append(problems, fmt.Sprintf("tier %q must be %q or %q", o.Tier, repo.Foundation, repo.Feature))
	}
	if strings.TrimSpace(o.Description) == "" {
		problems = append(problems, "description is required (one line, shown in the README and docs)")
	}
	if len(problems) > 0 {
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

// packageName returns the Go package name of a new module: its last
// segment, except that a <parent>/core module takes its parent's name, so
// callers write policy.Engine rather than core.Engine (ADR 0009). Existing
// core modules keep theirs.
func packageName(name string) string {
	if pkg := repo.PackageName(name); pkg != "core" || path.Dir(name) == "." {
		return pkg
	}
	return repo.PackageName(path.Dir(name))
}

// Create writes the module directory, adds it to the manifest and
// regenerates the derived files. It returns the files it created or
// changed, relative to root.
func Create(root string, m *repo.Manifest, o Options) ([]string, error) {
	o.Description = strings.TrimSpace(o.Description)
	if err := o.Validate(m); err != nil {
		return nil, err
	}
	dir := filepath.Join(root, o.Name)
	if _, err := os.Stat(dir); err == nil {
		return nil, fmt.Errorf("directory %s already exists", o.Name)
	}
	d := data{
		Name:        o.Name,
		Package:     packageName(o.Name),
		ImportPath:  m.ImportPath(o.Name),
		Go:          m.Go,
		Description: sentence(o.Description),
		// Two sentences: descriptions are often imperative ("Serve an MCP
		// server ..."), which does not read after "provides".
		DocSentence: "is the " + o.Name + " module. " + sentence(o.Description),
	}
	files, err := render(d)
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return nil, fmt.Errorf("create %s: %w", o.Name, err)
	}
	var written []string
	for name, content := range files {
		if err := os.WriteFile(filepath.Join(dir, name), content, 0o644); err != nil { //nolint:gosec // G306: committed source file.
			return nil, fmt.Errorf("write %s/%s: %w", o.Name, name, err)
		}
		written = append(written, o.Name+"/"+name)
	}

	m.Modules = append(m.Modules, repo.Module{Name: o.Name, Tier: o.Tier, Description: o.Description})
	if err := m.Save(root); err != nil {
		return nil, err
	}
	written = append(written, repo.ManifestFile)
	updated, err := gen.Write(root, m)
	if err != nil {
		return nil, err
	}
	return append(written, updated...), nil
}

// render executes every template; "x.tmpl" produces file "x".
func render(d data) (map[string][]byte, error) {
	out := map[string][]byte{}
	err := fs.WalkDir(templates, "templates", func(p string, e fs.DirEntry, err error) error {
		if err != nil || e.IsDir() {
			return err
		}
		tmpl, err := template.ParseFS(templates, p)
		if err != nil {
			return fmt.Errorf("parse %s: %w", p, err)
		}
		var b bytes.Buffer
		if err := tmpl.Execute(&b, d); err != nil {
			return fmt.Errorf("execute %s: %w", p, err)
		}
		out[strings.TrimSuffix(filepath.Base(p), ".tmpl")] = b.Bytes()
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("render templates: %w", err)
	}
	return out, nil
}

func sentence(s string) string {
	if s == "" || strings.HasSuffix(s, ".") {
		return s
	}
	return s + "."
}
