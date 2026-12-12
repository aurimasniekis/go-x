package release

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/aurimasniekis/go-x/scripts/internal/repo"
)

// Bump is the semver component a release increments.
type Bump int

// Bumps in increasing order of size.
const (
	BumpNone Bump = iota
	BumpPatch
	BumpMinor
	BumpMajor
)

func (b Bump) String() string {
	switch b {
	case BumpNone:
		return "none"
	case BumpPatch:
		return "patch"
	case BumpMinor:
		return "minor"
	case BumpMajor:
		return "major"
	}
	return fmt.Sprintf("Bump(%d)", int(b))
}

// APIResult is the API comparison of one module against its latest release.
type APIResult struct {
	Module string
	// Base is the latest released version ("" if never released).
	Base string
	// PathChanged is set when the module path differs from the base
	// release, i.e. the change starts a new major version.
	PathChanged  bool
	Incompatible []string
	Compatible   []string
}

// RequiredBump is the smallest version bump the API changes allow. Before
// v1, incompatible changes need a minor bump; from v1 on, a major one.
func (r APIResult) RequiredBump() Bump {
	switch {
	case r.Base == "":
		return BumpNone
	case len(r.Incompatible) > 0 && MajorNumber(r.Base) >= 1:
		return BumpMajor
	case len(r.Incompatible) > 0, len(r.Compatible) > 0:
		return BumpMinor
	default:
		return BumpPatch
	}
}

// Verdict applies the compatibility policy: breaking changes to a v1+
// module fail unless allowBreaking (the change is declared breaking).
func (r APIResult) Verdict(allowBreaking bool) (ok bool, note string) {
	switch {
	case r.Base == "":
		return true, "not released yet; nothing to compare"
	case r.PathChanged:
		return true, "module path changed: this starts a new major version"
	case len(r.Incompatible) == 0 && len(r.Compatible) == 0:
		return true, "no API changes since " + r.Base
	case len(r.Incompatible) == 0:
		return true, "compatible additions since " + r.Base + " (minor release)"
	case MajorNumber(r.Base) == 0:
		return true, "breaking changes since " + r.Base + ", allowed before v1 (the release bumps the minor version)"
	case allowBreaking:
		return true, "breaking changes since " + r.Base + " were declared; they must ship as a new major version with a /vN module path"
	default:
		return false, "breaking changes since " + r.Base + " in a v1+ module: keep the API compatible, or start a new major version and mark the change as breaking (`!`)"
	}
}

// APIDiff compares the exported API of module at the working tree against
// its latest release tag. It needs the apidiff tool on PATH and runs with
// GOWORK=off, so each version is built against its own go.mod.
func APIDiff(ctx context.Context, root string, m *repo.Manifest, module string) (APIResult, error) {
	res := APIResult{Module: module}
	base, err := LatestTag(ctx, root, module)
	if err != nil || base == "" {
		return res, err
	}
	res.Base = base

	tmp, err := os.MkdirTemp("", "gox-apidiff-")
	if err != nil {
		return res, fmt.Errorf("temp dir: %w", err)
	}
	defer func() { _ = os.RemoveAll(tmp) }()
	worktree := filepath.Join(tmp, "base")
	tag := Tag{Module: module, Version: base}.String()
	if _, err := repo.Git(ctx, root, "worktree", "add", "--detach", "--force", worktree, tag); err != nil {
		return res, err
	}
	defer func() { _, _ = repo.Git(context.WithoutCancel(ctx), root, "worktree", "remove", "--force", worktree) }()

	oldPath, err := modulePath(filepath.Join(worktree, module))
	if err != nil {
		return res, fmt.Errorf("%s: %w", tag, err)
	}
	newPath, err := modulePath(filepath.Join(root, module))
	if err != nil {
		return res, err
	}
	if oldPath != newPath {
		res.PathChanged = true
		return res, nil
	}

	env := []string{"GOWORK=off"}
	oldExport, newExport := filepath.Join(tmp, "old.export"), filepath.Join(tmp, "new.export")
	if _, err := repo.Run(ctx, filepath.Join(worktree, module), env, "apidiff", "-m", "-w", oldExport, oldPath); err != nil {
		return res, err
	}
	if _, err := repo.Run(ctx, filepath.Join(root, module), env, "apidiff", "-m", "-w", newExport, newPath); err != nil {
		return res, err
	}
	full, err := repo.Run(ctx, tmp, env, "apidiff", "-m", oldExport, newExport)
	if err != nil {
		return res, err
	}
	incompatible, err := repo.Run(ctx, tmp, env, "apidiff", "-m", "-incompatible", oldExport, newExport)
	if err != nil {
		return res, err
	}
	res.Incompatible = changeLines(incompatible)
	res.Compatible = compatibleLines(full)
	return res, nil
}

func modulePath(dir string) (string, error) {
	f, err := repo.ReadModFile(dir)
	if err != nil {
		return "", err
	}
	if f.Module == nil {
		return "", fmt.Errorf("%s: go.mod has no module line", dir)
	}
	return f.Module.Mod.Path, nil
}

// changeLines keeps the "- change" lines of apidiff output.
func changeLines(out string) []string {
	var lines []string
	for _, l := range repo.Lines(out) {
		if change, ok := strings.CutPrefix(l, "- "); ok {
			lines = append(lines, change)
		}
	}
	return lines
}

// compatibleLines extracts the "Compatible changes:" section.
func compatibleLines(out string) []string {
	_, section, ok := strings.Cut(out, "Compatible changes:")
	if !ok {
		return nil
	}
	return changeLines(section)
}

// Markdown renders API results as a report for a PR comment or job
// summary.
func Markdown(results []APIResult, allowBreaking bool) string {
	var b strings.Builder
	b.WriteString("## API compatibility\n\n")
	if len(results) == 0 {
		b.WriteString("No modules changed.\n")
		return b.String()
	}
	b.WriteString("| Module | Base | Result | Minimum bump |\n| ------ | ---- | ------ | ------------ |\n")
	for _, r := range results {
		ok, note := r.Verdict(allowBreaking)
		icon := "✅"
		if !ok {
			icon = "❌"
		} else if len(r.Incompatible) > 0 {
			icon = "⚠️"
		}
		base := r.Base
		if base == "" {
			base = "—"
		}
		fmt.Fprintf(&b, "| `%s` | %s | %s %s | %s |\n", r.Module, base, icon, note, r.RequiredBump())
	}
	for _, r := range results {
		if len(r.Incompatible)+len(r.Compatible) == 0 {
			continue
		}
		fmt.Fprintf(&b, "\n<details><summary><code>%s</code>: %d incompatible, %d compatible</summary>\n\n", r.Module, len(r.Incompatible), len(r.Compatible))
		for _, l := range r.Incompatible {
			fmt.Fprintf(&b, "- ❌ %s\n", l)
		}
		for _, l := range r.Compatible {
			fmt.Fprintf(&b, "- ➕ %s\n", l)
		}
		b.WriteString("\n</details>\n")
	}
	return b.String()
}
