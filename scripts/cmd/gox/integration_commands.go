package main

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"syscall"
	"time"

	"github.com/aurimasniekis/go-x/scripts/internal/changed"
	"github.com/aurimasniekis/go-x/scripts/internal/integration"
	"github.com/aurimasniekis/go-x/scripts/internal/repo"
)

func runIntegration(ctx context.Context, e *env, args []string) error {
	fs := newFlags("integration", e.stderr)
	list := fs.Bool("list", false, "print the selected suites as a JSON array (for CI matrices) instead of running them")
	base := fs.String("base", "", "with --list, only suites affected by changes since this git ref; empty selects all")
	only := fs.String("module", "", "run only this module's suites")
	suite := fs.String("suite", "", "run only suites of this name")
	race := fs.Bool("race", false, "run the tests with the race detector")
	dataplane := fs.String("dataplane", "", "the dataplane of a cluster suite; empty is its first")
	pr := fs.Bool("pull-request", false, "with --list, only the first dataplane of each cluster suite")
	summary := fs.String("summary", "", "also append the Markdown report to this file")
	if err := parseFlags(fs, args); err != nil {
		return err
	}
	m, err := repo.Load(e.root)
	if err != nil {
		return err
	}
	suites, err := integration.Load(e.root, m)
	if err != nil {
		return err
	}
	if *list {
		return listSuites(ctx, e, suites, *base, *pr)
	}
	suites = slices.DeleteFunc(suites, func(s integration.Suite) bool {
		return *only != "" && s.Module != *only || *suite != "" && s.Name != *suite
	})
	if len(suites) == 0 {
		return usageErrorf("no suite matches --module %q --suite %q (see %s)", *only, *suite, integration.ListFile)
	}
	runner := integration.Runner{Root: e.root, Out: e.stdout, Exec: execCommand, Race: *race, Dataplane: *dataplane}
	failed := false
	for i := range suites {
		s := suites[i]
		report := runner.Run(ctx, s)
		md := report.Markdown(s.Module + " " + s.Name)
		fmt.Fprintf(e.stdout, "\n%s", md)
		if *summary != "" {
			if err := appendFile(*summary, md+"\n"); err != nil {
				return err
			}
		}
		failed = failed || !report.OK()
	}
	if failed {
		return errFailed
	}
	return nil
}

// listSuites prints the suites that changes since base affect.
func listSuites(ctx context.Context, e *env, suites []integration.Suite, base string, pr bool) error {
	if base != "" {
		modules, err := changed.Modules(ctx, e.root, base, "HEAD")
		if err != nil {
			return err
		}
		files, ok, err := changed.Files(ctx, e.root, base, "HEAD")
		if err != nil {
			return err
		}
		if ok {
			suites = integration.Select(suites, modules, files)
		}
	}
	type entry struct {
		Module string `json:"module"`
		Suite  string `json:"suite"`
		// Dataplane is set for a suite with a cluster: one entry each.
		Dataplane string `json:"dataplane,omitempty"`
	}
	entries := make([]entry, 0, len(suites))
	for i := range suites {
		s := &suites[i]
		if s.Cluster == nil {
			entries = append(entries, entry{Module: s.Module, Suite: s.Name})
			continue
		}
		dataplanes := s.Cluster.Dataplanes
		if pr {
			dataplanes = dataplanes[:1]
		}
		for _, d := range dataplanes {
			entries = append(entries, entry{s.Module, s.Name, d})
		}
	}
	data, err := json.Marshal(entries)
	if err != nil {
		return fmt.Errorf("encode: %w", err)
	}
	fmt.Fprintln(e.stdout, string(data))
	return nil
}

// killDelay bounds waiting for the output of a program that was canceled.
const killDelay = 10 * time.Second

func execCommand(ctx context.Context, c integration.Command) error {
	cmd := exec.CommandContext(ctx, c.Args[0], c.Args[1:]...) //nolint:gosec // G204: tools with arguments from the checked-in list.
	// Cancel the program with everything it started (go test runs the test
	// binary as a child), so that cleanup is not kept waiting.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = killDelay
	cmd.Dir, cmd.Stdout, cmd.Stderr = c.Dir, c.Stdout, c.Stderr
	cmd.Env = append(os.Environ(), c.Env...)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("%s: %w", c.Args[0], err)
	}
	return nil
}

func appendFile(path, text string) (err error) {
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return fmt.Errorf("open summary: %w", err)
	}
	defer func() {
		if cerr := f.Close(); cerr != nil && err == nil {
			err = fmt.Errorf("close summary: %w", cerr)
		}
	}()
	if _, err := f.WriteString(text); err != nil {
		return fmt.Errorf("write summary: %w", err)
	}
	return nil
}
