package release

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"golang.org/x/mod/module"
	"golang.org/x/mod/semver"

	"github.com/aurimasniekis/go-x/scripts/internal/repo"
)

// ErrCheckFailed is returned when a release check fails; the details have
// been printed.
var ErrCheckFailed = errors.New("release check failed")

// CheckOptions configures Check.
type CheckOptions struct {
	Module string
	// Version is the version to release (X.Y.Z or vX.Y.Z). Empty means the
	// version in .release-please-manifest.json, as on the combined release PR branch.
	Version string
	// SkipClean skips the clean-tree check (for local dry runs).
	SkipClean bool
	Out       io.Writer
}

type step struct {
	name string
	run  func(ctx context.Context) (string, error)
}

// Check verifies that module is ready to be released at a version: a clean
// tree, no replace directives, sibling requirements on released versions,
// tidy go.mod, build, vet, tests and lint against published dependencies
// (GOWORK=off), an API diff that matches the version bump, and a changelog
// entry. It prints a checklist and returns ErrCheckFailed on failure.
func Check(ctx context.Context, root string, m *repo.Manifest, opts CheckOptions) error {
	if _, ok := m.Module(opts.Module); !ok {
		return fmt.Errorf("unknown module %q", opts.Module)
	}
	version, err := targetVersion(root, opts)
	if err != nil {
		return err
	}
	base, err := LatestTag(ctx, root, opts.Module)
	if err != nil {
		return err
	}
	dir := filepath.Join(root, opts.Module)
	env := []string{"GOWORK=off"}
	run := func(name string, args ...string) func(context.Context) (string, error) {
		return func(ctx context.Context) (string, error) {
			out, err := repo.Run(ctx, dir, env, name, args...)
			if err != nil && out != "" {
				// go test reports failures on standard output.
				return "", fmt.Errorf("%w\n%s", err, lastLines(out, 60))
			}
			return "", err
		}
	}

	fmt.Fprintf(opts.Out, "release-check %s %s (latest release: %s)\n", opts.Module, version, orNone(base))
	steps := []step{
		{"version is new and greater than the latest release", func(context.Context) (string, error) {
			return checkVersionOrder(base, version)
		}},
		{"clean working tree", func(ctx context.Context) (string, error) {
			if opts.SkipClean {
				return "skipped", nil
			}
			out, err := repo.Git(ctx, root, "status", "--porcelain")
			if err != nil {
				return "", err
			}
			if out != "" {
				return "", fmt.Errorf("uncommitted changes:\n%s", out)
			}
			return "", nil
		}},
		{"go.mod: no replace, siblings on released versions", func(ctx context.Context) (string, error) {
			return checkRequires(ctx, root, m, opts.Module)
		}},
		{"go mod tidy is clean", run("go", "mod", "tidy", "-diff")},
		{"go build (GOWORK=off)", run("go", "build", "./...")},
		{"go vet (GOWORK=off)", run("go", "vet", "./...")},
		{"go test -race (GOWORK=off)", run("go", "test", "-race", "-count=1", "./...")},
		{"golangci-lint (GOWORK=off)", run("golangci-lint", "run", "--allow-parallel-runners", "./...")},
		{"API changes fit the version bump", func(ctx context.Context) (string, error) {
			res, err := APIDiff(ctx, root, m, opts.Module)
			if err != nil {
				return "", err
			}
			return checkBump(res, base, version)
		}},
		{"CHANGELOG.md has an entry for the version", func(context.Context) (string, error) {
			return "", checkChangelog(filepath.Join(dir, "CHANGELOG.md"), version)
		}},
	}
	failed := 0
	for _, s := range steps {
		note, err := s.run(ctx)
		switch {
		case err != nil:
			failed++
			fmt.Fprintf(opts.Out, "  ✗ %s\n      %s\n", s.name, strings.ReplaceAll(err.Error(), "\n", "\n      "))
		case note != "":
			fmt.Fprintf(opts.Out, "  ✓ %s (%s)\n", s.name, note)
		default:
			fmt.Fprintf(opts.Out, "  ✓ %s\n", s.name)
		}
	}
	if failed > 0 {
		fmt.Fprintf(opts.Out, "%d check(s) failed\n", failed)
		return ErrCheckFailed
	}
	fmt.Fprintln(opts.Out, "ready to release")
	return nil
}

// lastLines returns the last n lines of s.
func lastLines(s string, n int) string {
	lines := strings.Split(s, "\n")
	if len(lines) > n {
		lines = append([]string{"..."}, lines[len(lines)-n:]...)
	}
	return strings.Join(lines, "\n")
}

func orNone(s string) string {
	if s == "" {
		return "none"
	}
	return s
}

// targetVersion resolves the version to check.
func targetVersion(root string, opts CheckOptions) (string, error) {
	if opts.Version != "" {
		return NormalizeVersion(opts.Version)
	}
	data, err := os.ReadFile(filepath.Join(root, ".release-please-manifest.json"))
	if err != nil {
		return "", fmt.Errorf("no --version given and %w", err)
	}
	var versions map[string]string
	if err := json.Unmarshal(data, &versions); err != nil {
		return "", fmt.Errorf("decode .release-please-manifest.json: %w", err)
	}
	v, ok := versions[opts.Module]
	if !ok {
		return "", fmt.Errorf("no --version given and .release-please-manifest.json has no entry for %q (it is added by the release PR)", opts.Module)
	}
	return NormalizeVersion(v)
}

func checkVersionOrder(base, version string) (string, error) {
	if base == "" {
		return "first release", nil
	}
	if semver.Compare(version, base) <= 0 {
		return "", fmt.Errorf("%s is not greater than the latest release %s", version, base)
	}
	return "", nil
}

// checkRequires rejects replace directives and sibling requirements that
// point at unreleased code (pseudo-versions or versions without a tag). It
// notes siblings with unreleased changes: if this module needs them, the
// sibling must be released first and this module's go.mod bumped.
func checkRequires(ctx context.Context, root string, m *repo.Manifest, name string) (string, error) {
	f, err := repo.ReadModFile(filepath.Join(root, name))
	if err != nil {
		return "", err
	}
	var problems, notes []string
	if len(f.Replace) > 0 {
		problems = append(problems, "go.mod has replace directives")
	}
	for _, req := range f.Require {
		sib, ok := m.SiblingOf(req.Mod.Path)
		if _, listed := m.Module(sib); !ok || !listed {
			continue // not a go-x module, or a retired one: an external dependency
		}
		v := req.Mod.Version
		if module.IsPseudoVersion(v) {
			problems = append(problems, fmt.Sprintf("requires %s@%s, a pseudo-version of unreleased code: release %s first, then `make bump-sibling DEP=%s`", req.Mod.Path, v, sib, sib))
			continue
		}
		tag := Tag{Module: sib, Version: v}
		if !TagExists(ctx, root, tag) {
			problems = append(problems, fmt.Sprintf("requires %s@%s but tag %s does not exist", req.Mod.Path, v, tag))
			continue
		}
		out, err := repo.Git(ctx, root, "log", "--oneline", tag.String()+"..HEAD", "--", sib)
		if err != nil {
			return "", err
		}
		if n := len(repo.Lines(out)); n > 0 {
			notes = append(notes, fmt.Sprintf("%s has %d unreleased commit(s) since %s", sib, n, v))
		}
	}
	if len(problems) > 0 {
		return "", errors.New(strings.Join(problems, "\n"))
	}
	if len(notes) > 0 {
		return "note: " + strings.Join(notes, "; ") + "; if this release needs them, release those first", nil
	}
	return "", nil
}

// checkBump fails when the intended version bump is smaller than the API
// changes require, or when breaking changes would land in a v1+ release
// without a new module path.
func checkBump(res APIResult, base, version string) (string, error) {
	if res.Base == "" {
		return "first release", nil
	}
	_, note := res.Verdict(false)
	if res.PathChanged {
		return note, nil
	}
	have := bumpBetween(base, version)
	need := res.RequiredBump()
	if need == BumpMajor {
		return "", fmt.Errorf("%s; a v1+ module cannot break its API in place: create a /v%d module path (see docs/versioning)", note, MajorNumber(base)+1)
	}
	if have < need {
		return "", fmt.Errorf("%s: needs at least a %s bump, but %s -> %s is a %s bump", note, need, base, version, have)
	}
	return note, nil
}

// bumpBetween classifies the change from one version to the next.
func bumpBetween(from, to string) Bump {
	switch {
	case semver.Major(from) != semver.Major(to):
		return BumpMajor
	case semver.MajorMinor(from) != semver.MajorMinor(to):
		return BumpMinor
	default:
		return BumpPatch
	}
}

// changelogHeading matches release-please headings such as
// "## [0.1.0](https://...) (2026-12-12)" and plain "## 0.1.0" or "## v0.1.0".
func changelogHeading(version string) *regexp.Regexp {
	v := regexp.QuoteMeta(strings.TrimPrefix(version, "v"))
	return regexp.MustCompile(`(?m)^#{2,3} \[?v?` + v + `\]?(\s|\(|$)`)
}

func checkChangelog(path, version string) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read changelog: %w", err)
	}
	if !changelogHeading(version).Match(data) {
		return fmt.Errorf("%s has no heading for %s (release-please adds it in the release PR)", filepath.Base(path), version)
	}
	return nil
}
