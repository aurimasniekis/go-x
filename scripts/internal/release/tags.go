// Package release implements the release tooling for go-x modules: tag
// discovery, API compatibility checks (apidiff), pre-release checks,
// post-release verification against the module proxy and bumping sibling
// requirements.
package release

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"golang.org/x/mod/semver"

	"github.com/aurimasniekis/go-x/scripts/internal/repo"
)

// ErrBadTag is returned for tags that are not <module>/vX.Y.Z.
var ErrBadTag = errors.New("tag must be <module>/vX.Y.Z")

// Tag is a parsed module release tag.
type Tag struct {
	Module  string // module directory name, e.g. "ulid"
	Version string // semver with a leading v, e.g. "v0.1.0"
}

func (t Tag) String() string { return t.Module + "/" + t.Version }

// ParseTag parses a <module>/vX.Y.Z tag.
func ParseTag(s string) (Tag, error) {
	// Nested modules have slashes in their name (claude/headless/v0.1.0);
	// versions never do, so the version starts after the last slash.
	i := strings.LastIndex(s, "/")
	module, version, ok := s[:max(i, 0)], s[i+1:], i >= 0
	if !ok || module == "" || !semver.IsValid(version) || semver.Canonical(version) != version {
		return Tag{}, fmt.Errorf("%w: %q", ErrBadTag, s)
	}
	return Tag{Module: module, Version: version}, nil
}

// NormalizeVersion turns "1.2.3" or "v1.2.3" into "v1.2.3".
func NormalizeVersion(v string) (string, error) {
	if !strings.HasPrefix(v, "v") {
		v = "v" + v
	}
	if !semver.IsValid(v) || semver.Canonical(v) != v {
		return "", fmt.Errorf("invalid version %q (want X.Y.Z)", v)
	}
	return v, nil
}

// ImportPath returns the module path of module at version: major versions
// 2 and up carry a /vN suffix.
func ImportPath(m *repo.Manifest, module, version string) string {
	p := m.ImportPath(module)
	if major := semver.Major(version); major != "v0" && major != "v1" {
		p += "/" + major
	}
	return p
}

// MajorNumber returns the major version as an integer (v0.3.1 -> 0).
func MajorNumber(version string) int {
	n, _ := strconv.Atoi(strings.TrimPrefix(semver.Major(version), "v"))
	return n
}

// LatestTag returns the highest released version of module, ignoring
// prerelease tags, or "" if the module has never been released.
func LatestTag(ctx context.Context, root, module string) (string, error) {
	out, err := repo.Git(ctx, root, "tag", "--list", module+"/v*")
	if err != nil {
		return "", err
	}
	latest := ""
	for _, line := range repo.Lines(out) {
		t, err := ParseTag(line)
		if err != nil || t.Module != module || semver.Prerelease(t.Version) != "" {
			continue
		}
		if latest == "" || semver.Compare(t.Version, latest) > 0 {
			latest = t.Version
		}
	}
	return latest, nil
}

// TagExists reports whether the tag exists locally.
func TagExists(ctx context.Context, root string, tag Tag) bool {
	_, err := repo.Git(ctx, root, "rev-parse", "--verify", "--quiet", "refs/tags/"+tag.String())
	return err == nil
}
