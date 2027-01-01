// Package changed works out which library modules and examples a change
// affects: the modules whose files changed, every module or example that
// depends on them, and everything when shared configuration changed.
//
// The manifest (modules.json) is shared configuration too, but its content is
// compared before everything is selected: a change that only adds modules or
// edits their entries selects those modules (see [Modules]).
package changed

import (
	"context"
	"encoding/json"
	"path"
	"reflect"
	"slices"
	"strings"

	"github.com/aurimasniekis/go-x/scripts/internal/repo"
)

// IsShared reports whether a change to file (slash-separated, relative to
// the repository root) can affect how every module is built or checked. It
// judges the path alone; [Modules] also reads what changed in the manifest.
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
	files, _, ok, err = diff(ctx, root, base, head)
	return files, ok, err
}

// diff is Files that also returns the merge base the files were compared
// with.
func diff(ctx context.Context, root, base, head string) (files []string, mergeBase string, ok bool, err error) {
	if base == "" || strings.Trim(base, "0") == "" {
		return nil, "", false, nil
	}
	mergeBase, err = repo.Git(ctx, root, "merge-base", base, head)
	if err != nil {
		return nil, "", false, nil //nolint:nilerr // An unknown base (shallow clone, force push) means "check everything", not failure.
	}
	out, err := repo.Git(ctx, root, "diff", "--name-only", "--no-renames", mergeBase, head)
	if err != nil {
		return nil, "", false, err
	}
	return repo.Lines(out), mergeBase, true, nil
}

// Option configures [Modules].
type Option func(*options)

type options struct{ sharedManifest bool }

// WithSharedManifest makes any change of the manifest select everything,
// without looking at what changed in it. CI uses it for pushes to main.
func WithSharedManifest() Option { return func(o *options) { o.sharedManifest = true } }

// Modules returns the modules and examples affected by the changes between
// base and head.
//
// A changed manifest is compared between the merge base and head. Added
// entries select their modules and changed entries select theirs, both with
// their dependents, on top of what the other files select. Everything is
// selected when a module was removed, renamed or moved in the list, when a
// top-level field changed, when either version cannot be read in full, or
// when the checked-out manifest lacks a module to select.
func Modules(ctx context.Context, root, base, head string, opts ...Option) ([]string, error) {
	var o options
	for _, opt := range opts {
		opt(&o)
	}
	m, err := repo.Load(root)
	if err != nil {
		return nil, err
	}
	files, mergeBase, ok, err := diff(ctx, root, base, head)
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
	if !o.sharedManifest && slices.Contains(files, repo.ManifestFile) {
		if names, local := manifestChange(ctx, root, m, mergeBase, head); local {
			files = slices.DeleteFunc(files, func(f string) bool { return f == repo.ManifestFile })
			// A module's name is its directory, so Select takes it as a
			// changed path.
			files = append(files, names...)
		}
	}
	return Select(m, deps, files), nil
}

// manifestChange returns the modules whose manifest entries were added or
// changed between the two commits. local is false when the change, or any
// doubt about it, can affect other modules; m is the checked-out manifest.
func manifestChange(ctx context.Context, root string, m *repo.Manifest, from, to string) (names []string, local bool) {
	before, ok := manifestAt(ctx, root, from)
	if !ok {
		return nil, false
	}
	after, ok := manifestAt(ctx, root, to)
	if !ok {
		return nil, false
	}
	names, local = changedEntries(before, after)
	for _, name := range names {
		if _, listed := m.Module(name); !listed {
			return nil, false
		}
	}
	return names, local
}

// manifestAt reads the manifest of a commit. ok is false when it is missing
// or is not exactly one JSON value with only known fields.
func manifestAt(ctx context.Context, root, commit string) (*repo.Manifest, bool) {
	data, err := repo.Git(ctx, root, "show", commit+":"+repo.ManifestFile)
	if err != nil || !json.Valid([]byte(data)) {
		return nil, false
	}
	dec := json.NewDecoder(strings.NewReader(data))
	dec.DisallowUnknownFields()
	var m repo.Manifest
	if err := dec.Decode(&m); err != nil {
		return nil, false
	}
	return &m, true
}

// changedEntries compares two manifests. local is true only when every module
// of before is still listed in after, in the same order, and nothing outside
// the module list differs; names are then the added and edited modules.
func changedEntries(before, after *repo.Manifest) (names []string, local bool) {
	// Compare whole values, so that a field added to the manifest later is
	// covered without changing this function.
	oldTop, newTop := *before, *after
	oldTop.Modules, newTop.Modules = nil, nil
	if !reflect.DeepEqual(oldTop, newTop) {
		return nil, false
	}
	old := make(map[string]repo.Module, len(before.Modules))
	for _, mod := range before.Modules {
		old[mod.Name] = mod
	}
	seen := make(map[string]bool, len(after.Modules))
	var kept []string
	for _, mod := range after.Modules {
		if seen[mod.Name] {
			return nil, false
		}
		seen[mod.Name] = true
		prev, ok := old[mod.Name]
		if ok {
			kept = append(kept, mod.Name)
		}
		if !ok || !reflect.DeepEqual(prev, mod) {
			names = append(names, mod.Name)
		}
	}
	// A removal, a rename, a reorder and a duplicate in before all differ here.
	if !slices.Equal(before.Names(), kept) {
		return nil, false
	}
	return names, true
}
