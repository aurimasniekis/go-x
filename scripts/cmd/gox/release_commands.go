package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/scripts/internal/patchcov"
	"github.com/aurimasniekis/go-x/scripts/internal/release"
	"github.com/aurimasniekis/go-x/scripts/internal/repo"
	"github.com/aurimasniekis/go-x/scripts/internal/scaffold"
)

func runNewModule(_ context.Context, e *env, args []string) error {
	fs := newFlags("new-module", e.stderr)
	name := fs.String("name", "", "module name: lowercase letters and digits, also the package name")
	tier := fs.String("tier", "", "dependency tier: foundation or feature")
	desc := fs.String("desc", "", "one-line description for the README and docs")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	m, err := repo.Load(e.root)
	if err != nil {
		return err
	}
	files, err := scaffold.Create(e.root, m, scaffold.Options{Name: *name, Tier: repo.Tier(*tier), Description: *desc})
	if err != nil {
		return err
	}
	for _, f := range files {
		fmt.Fprintf(e.stdout, "wrote %s\n", f)
	}
	fmt.Fprintf(e.stdout, "\nNext: fill in the TODOs in %s/, then run `make check MODULE=%s`.\n", *name, *name)
	return nil
}

func writeReport(path, report string) error {
	if path == "" {
		return nil
	}
	if err := os.WriteFile(path, []byte(report), 0o644); err != nil { //nolint:gosec // G306: CI report file.
		return fmt.Errorf("write report: %w", err)
	}
	return nil
}

func runAPIDiff(ctx context.Context, e *env, args []string) error {
	fs := newFlags("apidiff", e.stderr)
	only := fs.String("only", "", "comma-separated modules (default: all)")
	allowBreaking := fs.Bool("allow-breaking", false, "the change is declared breaking (`!` in the PR title or a BREAKING CHANGE footer)")
	report := fs.String("markdown", "", "also write a Markdown report to this file")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	m, err := repo.Load(e.root)
	if err != nil {
		return err
	}
	names, err := selectModules(m, m.Names(), *only)
	if err != nil {
		return err
	}
	results := make([]release.APIResult, 0, len(names))
	failed := false
	for _, name := range names {
		res, err := release.APIDiff(ctx, e.root, m, name)
		if err != nil {
			return fmt.Errorf("%s: %w", name, err)
		}
		results = append(results, res)
		ok, note := res.Verdict(*allowBreaking)
		failed = failed || !ok
		mark := "ok"
		if !ok {
			mark = "FAIL"
		}
		fmt.Fprintf(e.stdout, "%s: %s: %s\n", name, mark, note)
		for _, l := range res.Incompatible {
			fmt.Fprintf(e.stdout, "  - incompatible: %s\n", l)
		}
		for _, l := range res.Compatible {
			fmt.Fprintf(e.stdout, "  + compatible: %s\n", l)
		}
	}
	if err := writeReport(*report, release.Markdown(results, *allowBreaking)); err != nil {
		return err
	}
	if failed {
		return errFailed
	}
	return nil
}

func runPatchcov(ctx context.Context, e *env, args []string) error {
	fs := newFlags("patchcov", e.stderr)
	base := fs.String("base", "", "base git ref to diff against (required)")
	threshold := fs.Float64("threshold", 80, "minimum percentage of changed statement lines covered")
	report := fs.String("markdown", "", "also write a Markdown report to this file")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return usageErrorf("%v", err)
	}
	if *base == "" || fs.NArg() == 0 {
		return usageErrorf("usage: gox patchcov --base REF PROFILE...")
	}
	m, err := repo.Load(e.root)
	if err != nil {
		return err
	}
	res, err := patchcov.Run(ctx, e.root, m.Root, *base, fs.Args())
	if err != nil {
		return err
	}
	md := patchcov.Markdown(res, *threshold)
	fmt.Fprint(e.stdout, md)
	if err := writeReport(*report, md); err != nil {
		return err
	}
	if res.Percent() < *threshold {
		return errFailed
	}
	return nil
}

func runReleaseCheck(ctx context.Context, e *env, args []string) error {
	fs := newFlags("release-check", e.stderr)
	module := fs.String("module", "", "module to check (required)")
	version := fs.String("version", "", "version to release; default: the module's entry in .release-please-manifest.json")
	skipClean := fs.Bool("skip-clean", false, "do not require a clean working tree (local dry runs)")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *module == "" {
		return usageErrorf("--module is required")
	}
	m, err := repo.Load(e.root)
	if err != nil {
		return err
	}
	err = release.Check(ctx, e.root, m, release.CheckOptions{Module: *module, Version: *version, SkipClean: *skipClean, Out: e.stdout})
	if errors.Is(err, release.ErrCheckFailed) {
		return errFailed
	}
	return err
}

func runReleaseVerify(ctx context.Context, e *env, args []string) error {
	fs := newFlags("release-verify", e.stderr)
	tags := fs.String("tag", "", "comma-separated release tags, e.g. ulid/v0.1.0 (required)")
	attempts := fs.Int("attempts", 10, "how many times to ask the proxy")
	delay := fs.Duration("delay", 15*time.Second, "wait between attempts")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *tags == "" {
		return usageErrorf("--tag is required")
	}
	m, err := repo.Load(e.root)
	if err != nil {
		return err
	}
	v := release.Verifier{
		Attempts: *attempts,
		Delay:    *delay,
		Out:      func(format string, a ...any) { fmt.Fprintf(e.stdout, format, a...) },
	}
	for s := range strings.SplitSeq(*tags, ",") {
		tag, err := release.ParseTag(strings.TrimSpace(s))
		if err != nil {
			return usageErrorf("%v", err)
		}
		if _, ok := m.Module(tag.Module); !ok {
			return usageErrorf("tag %s: unknown module %q", tag, tag.Module)
		}
		if _, err := v.Verify(ctx, m, tag); err != nil {
			return err
		}
	}
	return nil
}

func runBumpSibling(ctx context.Context, e *env, args []string) error {
	fs := newFlags("bump-sibling", e.stderr)
	dep := fs.String("dep", "", "the released sibling module to require (required)")
	version := fs.String("version", "", "version to require; default: its latest release tag")
	only := fs.String("only", "", "comma-separated modules or examples (examples/<name>) to update; default: every module and example that requires --dep")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	if *dep == "" {
		return usageErrorf("--dep is required")
	}
	m, err := repo.Load(e.root)
	if err != nil {
		return err
	}
	var targets []string
	if *only != "" {
		if targets, err = selectFrom(m.AllNames(), nil, *only); err != nil {
			return err
		}
	}
	updated, err := release.BumpSibling(ctx, e.root, m, *dep, *version, targets)
	if err != nil {
		return err
	}
	if len(updated) == 0 {
		fmt.Fprintf(e.stdout, "no module requires %s\n", *dep)
	}
	for _, name := range updated {
		fmt.Fprintf(e.stdout, "updated %s/go.mod\n", name)
	}
	return nil
}
