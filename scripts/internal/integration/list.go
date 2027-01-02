// Package integration runs the opt-in tests of modules (build tag
// "integration") and judges them: every selected test is verified, failed or
// not verified, and only "all verified" passes. A test that skips is not
// verified, so a missing prerequisite never looks like a passed guarantee.
package integration

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/aurimasniekis/go-x/scripts/internal/repo"
)

// ListFile is the list of suites, relative to the repository root.
const ListFile = ".github/integration.json"

// WorkflowFile is the workflow that runs the suites.
const WorkflowFile = ".github/workflows/integration.yml"

// ToolingModule is the module of the repository's own tooling. It is not in the
// manifest, but may have suites.
const ToolingModule = "scripts"

// ErrList reports an invalid suite list.
var ErrList = errors.New("integration: invalid " + ListFile)

// Suite is one set of opt-in tests of a module or an example.
type Suite struct {
	// Module is the module whose tests run: one of the manifest, an example
	// (examples/<name>) or ToolingModule.
	Module string `json:"module"`
	// Name tells the suites of a module apart.
	Name string `json:"suite"`
	// Run is the `go test -run` pattern.
	Run string `json:"run"`
	// Require names the tests and subtests that must pass. A test that is
	// renamed, removed or not reached is then not verified instead of gone.
	Require []string `json:"require"`
	// Docker says that the tests need a Docker engine. It is implied by
	// Images and Containers.
	Docker bool `json:"docker,omitempty"`
	// MinEngine is the oldest Docker engine the tests accept, as
	// "major.minor". A suite that needs Docker has one.
	MinEngine string `json:"min_engine,omitempty"`
	// Images maps an environment variable to an image pinned by digest; the
	// image is pulled first and the variable holds its reference.
	Images map[string]string `json:"images,omitempty"`
	// Containers maps an environment variable to an image pinned by digest;
	// a container is started from it and the variable holds its name.
	Containers map[string]string `json:"containers,omitempty"`
	// Cluster asks for a throwaway kind cluster. It needs Docker.
	Cluster *Cluster `json:"cluster,omitempty"`
	// Pins are the list's pins of kind, set by Load on a suite with a cluster.
	Pins *Pins `json:"-"`
}

// NeedsDocker reports whether the suite needs a Docker engine.
func (s Suite) NeedsDocker() bool {
	return s.Docker || len(s.Images) > 0 || len(s.Containers) > 0 || s.Cluster != nil
}

var (
	namePattern   = regexp.MustCompile(`^[a-z0-9]+(-[a-z0-9]+)*$`)
	envPattern    = regexp.MustCompile(`^[A-Z][A-Z0-9_]*$`)
	pinnedPattern = regexp.MustCompile(`^[a-z0-9][a-zA-Z0-9._/:-]*@sha256:[0-9a-f]{64}$`)
)

// Load reads and validates the suite list of the repository at root. Every
// problem is reported, wrapped in ErrList.
func Load(root string, m *repo.Manifest) ([]Suite, error) {
	data, err := os.ReadFile(filepath.Join(root, ListFile))
	if err != nil {
		return nil, fmt.Errorf("integration: read list: %w", err)
	}
	var list struct {
		Kind   *Pins   `json:"kind"`
		Suites []Suite `json:"suites"`
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&list); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrList, err)
	}
	var problems []string
	if len(list.Suites) == 0 {
		problems = append(problems, "no suites")
	}
	seen := map[string]bool{}
	if list.Kind != nil || slices.ContainsFunc(list.Suites, func(s Suite) bool { return s.Cluster != nil }) {
		problems = append(problems, list.Kind.check()...)
	}
	for i := range list.Suites {
		s := &list.Suites[i]
		id := s.Module + "/" + s.Name
		add := func(format string, args ...any) {
			problems = append(problems, id+": "+fmt.Sprintf(format, args...))
		}
		if s.Cluster != nil {
			// Images pulled for these would be left on the host.
			if len(s.Images) > 0 || len(s.Containers) > 0 {
				add("a suite with a cluster lists its images under cluster, not images or containers")
			}
			s.Pins = list.Kind
			for _, p := range s.Cluster.check() {
				add("%s", p)
			}
		}
		if _, ok := m.Module(s.Module); !ok && s.Module != ToolingModule && !slices.Contains(m.Examples, s.Module) {
			add("unknown module")
		}
		if !namePattern.MatchString(s.Name) {
			add("suite name must be lowercase words joined by '-'")
		}
		if seen[id] {
			add("listed twice")
		}
		seen[id] = true
		if _, err := regexp.Compile(s.Run); err != nil || s.Run == "" {
			add("run must be a test name pattern")
		}
		if _, ok := engineVersion(s.MinEngine); s.NeedsDocker() && !ok {
			add("min_engine must be a version such as 28.0")
		}
		if len(s.Require) == 0 {
			add("require must name at least one test")
		}
		for _, images := range []map[string]string{s.Images, s.Containers} {
			for env, image := range images {
				if !envPattern.MatchString(env) {
					add("%q is not an environment variable name", env)
				}
				if !pinnedPattern.MatchString(image) {
					add("image %q is not pinned by digest (name@sha256:...)", image)
				}
			}
		}
		for env := range s.Images {
			if _, ok := s.Containers[env]; ok {
				add("%s is both an image and a container", env)
			}
		}
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return nil, fmt.Errorf("%w: %s", ErrList, strings.Join(problems, "; "))
	}
	return list.Suites, nil
}

// Select returns the suites a change affects: those of the changed modules
// (dependents included, as the caller computed them), those of the tooling when
// a file of it changed, or every suite when the list or the workflow changed.
func Select(suites []Suite, modules, files []string) []Suite {
	if slices.Contains(files, ListFile) || slices.Contains(files, WorkflowFile) {
		return suites
	}
	var out []Suite
	for i := range suites {
		s := &suites[i]
		tooling := s.Module == ToolingModule && slices.ContainsFunc(files, func(f string) bool {
			return strings.HasPrefix(f, ToolingModule+"/")
		})
		if tooling || slices.Contains(modules, s.Module) {
			out = append(out, *s)
		}
	}
	return out
}
