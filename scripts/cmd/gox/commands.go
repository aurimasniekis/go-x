package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/aurimasniekis/go-x/scripts/internal/changed"
	"github.com/aurimasniekis/go-x/scripts/internal/gen"
	"github.com/aurimasniekis/go-x/scripts/internal/repo"
	"github.com/aurimasniekis/go-x/scripts/internal/structure"
)

// findRoot locates the repository root from the GOX_ROOT environment
// variable or by searching upwards from the working directory.
func findRoot() (string, error) {
	if root := os.Getenv("GOX_ROOT"); root != "" {
		return filepath.Abs(root)
	}
	wd, err := os.Getwd()
	if err != nil {
		return "", fmt.Errorf("working directory: %w", err)
	}
	return repo.FindRoot(wd)
}

// selectModules filters names by a comma-separated list, rejecting unknown
// names so a typo in MODULE= fails instead of silently doing nothing.
func selectModules(m *repo.Manifest, names []string, only string) ([]string, error) {
	return selectFrom(m.Names(), names, only)
}

// selectFrom filters names by a comma-separated list that may only name
// entries of known.
func selectFrom(known, names []string, only string) ([]string, error) {
	if only == "" {
		return names, nil
	}
	var out []string
	for name := range strings.SplitSeq(only, ",") {
		name = strings.TrimSpace(name)
		if !slices.Contains(known, name) {
			return nil, usageErrorf("unknown module %q (known: %s)", name, strings.Join(known, ", "))
		}
		out = append(out, name)
	}
	return out, nil
}

func printNames(e *env, names []string, asJSON bool) error {
	if asJSON {
		if names == nil {
			names = []string{}
		}
		data, err := json.Marshal(names)
		if err != nil {
			return fmt.Errorf("encode: %w", err)
		}
		fmt.Fprintln(e.stdout, string(data))
		return nil
	}
	for _, n := range names {
		fmt.Fprintln(e.stdout, n)
	}
	return nil
}

func runModules(_ context.Context, e *env, args []string) error {
	fs := newFlags("modules", e.stderr)
	asJSON := fs.Bool("json", false, "print a JSON array (for CI matrices)")
	only := fs.String("only", "", "comma-separated module names to select (validated)")
	tier := fs.String("tier", "", "only modules of this tier")
	examples := fs.Bool("examples", false, "also list the example modules (examples/<name>), which --only then accepts too")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	m, err := repo.Load(e.root)
	if err != nil {
		return err
	}
	all := m.Names()
	if *examples {
		all = m.AllNames()
	}
	names, err := selectFrom(all, all, *only)
	if err != nil {
		return err
	}
	if *tier != "" {
		var filtered []string
		for _, n := range names {
			if mod, _ := m.Module(n); string(mod.Tier) == *tier {
				filtered = append(filtered, n)
			}
		}
		names = filtered
	}
	return printNames(e, names, *asJSON)
}

func runChanged(ctx context.Context, e *env, args []string) error {
	fs := newFlags("changed", e.stderr)
	base := fs.String("base", "", "base git ref or commit; empty or all-zero selects every module")
	head := fs.String("head", "HEAD", "head git ref or commit")
	asJSON := fs.Bool("json", false, "print a JSON array (for CI matrices)")
	libraries := fs.Bool("libraries", false, "list library modules only, leaving out examples")
	manifestShared := fs.Bool("manifest-shared", false, "select every module when modules.json changed, without comparing its entries")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	var opts []changed.Option
	if *manifestShared {
		opts = append(opts, changed.WithSharedManifest())
	}
	names, err := changed.Modules(ctx, e.root, *base, *head, opts...)
	if err != nil {
		return err
	}
	if *libraries {
		m, err := repo.Load(e.root)
		if err != nil {
			return err
		}
		names = slices.DeleteFunc(names, func(n string) bool { _, ok := m.Module(n); return !ok })
	}
	return printNames(e, names, *asJSON)
}

func runWork(_ context.Context, e *env, args []string) error {
	fs := newFlags("work", e.stderr)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	m, err := repo.Load(e.root)
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(e.root, "go.work"), gen.WorkFile(m), 0o644); err != nil { //nolint:gosec // G306: local, gitignored file.
		return fmt.Errorf("write go.work: %w", err)
	}
	return nil
}

func runCheckStructure(ctx context.Context, e *env, args []string) error {
	fs := newFlags("check-structure", e.stderr)
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	problems, err := structure.Check(ctx, e.root)
	if err != nil {
		return err
	}
	if err := printProblems(e.stdout, "structure", problems); err != nil {
		return err
	}
	fmt.Fprintln(e.stdout, "structure: ok")
	return nil
}

func runGen(_ context.Context, e *env, args []string) error {
	fs := newFlags("gen", e.stderr)
	check := fs.Bool("check", false, "fail if generated files are out of date instead of writing them")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	m, err := repo.Load(e.root)
	if err != nil {
		return err
	}
	if *check {
		stale, err := gen.Check(e.root, m)
		if err != nil {
			return err
		}
		broken, err := gen.CheckLinks(e.root, m)
		if err != nil {
			return err
		}
		problems := make([]string, 0, len(stale)+len(broken))
		for _, p := range stale {
			problems = append(problems, p+" is out of date (run `make gen`)")
		}
		return printProblems(e.stdout, "gen", append(problems, broken...))
	}
	written, err := gen.Write(e.root, m)
	if err != nil {
		return err
	}
	for _, p := range written {
		fmt.Fprintf(e.stdout, "updated %s\n", p)
	}
	return nil
}
