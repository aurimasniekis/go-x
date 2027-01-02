// Command gox automates the go-x repository: module discovery, change
// detection, structure and tier checks, generated files, scaffolding and
// release checks. Every subcommand backs a Makefile target.
//
// Usage:
//
//	gox <command> [flags]
//
// Run `gox help` for the list of commands.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"
)

// errFailed signals that a check ran and found problems; the details were
// already printed, so main only sets the exit code.
var errFailed = errors.New("check failed")

// command is one gox subcommand.
type command struct {
	name    string
	summary string
	run     func(ctx context.Context, env *env, args []string) error
}

// env carries what every command needs.
type env struct {
	root   string
	stdout io.Writer
	stderr io.Writer
}

func commands() []command {
	return []command{
		{"modules", "list library modules (names, or JSON with --json)", runModules},
		{"changed", "list modules affected by changes since --base", runChanged},
		{"work", "write go.work for local development", runWork},
		{"check-structure", "enforce layout, tier, naming and registry rules", runCheckStructure},
		{"gen", "regenerate the README table, docs pages and registries (--check to verify)", runGen},
		{"new-module", "scaffold a module and register it (--name, --tier, --desc)", runNewModule},
		{"apidiff", "compare module APIs with their latest release", runAPIDiff},
		{"patchcov", "coverage of changed lines since --base from cover profiles", runPatchcov},
		{"release-check", "verify a module is ready to release (--module [--version])", runReleaseCheck},
		{"release-verify", "verify a released tag resolves via the module proxy (--tag)", runReleaseVerify},
		{"bump-sibling", "require the latest release of --dep in dependent modules", runBumpSibling},
		{"integration", "run opt-in test suites; a skipped test fails (--list for the CI matrix)", runIntegration},
	}
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := run(ctx, os.Args[1:], os.Stdout, os.Stderr)
	stop()
	os.Exit(code)
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	cmds := commands()
	if len(args) == 0 || args[0] == "help" || args[0] == "-h" || args[0] == "--help" {
		usage(stdout, cmds)
		if len(args) == 0 {
			return 2
		}
		return 0
	}
	i := slices.IndexFunc(cmds, func(c command) bool { return c.name == args[0] })
	if i < 0 {
		fmt.Fprintf(stderr, "gox: unknown command %q\n\n", args[0])
		usage(stderr, cmds)
		return 2
	}
	root, err := findRoot()
	if err != nil {
		fmt.Fprintf(stderr, "gox: %v\n", err)
		return 1
	}
	e := &env{root: root, stdout: stdout, stderr: stderr}
	err = cmds[i].run(ctx, e, args[1:])
	switch {
	case err == nil:
		return 0
	case errors.Is(err, flag.ErrHelp):
		return 0
	case errors.Is(err, errUsage):
		fmt.Fprintf(stderr, "gox %s: %v\n", args[0], err)
		return 2
	case errors.Is(err, errFailed):
		return 1
	default:
		fmt.Fprintf(stderr, "gox %s: %v\n", args[0], err)
		return 1
	}
}

func usage(w io.Writer, cmds []command) {
	fmt.Fprintln(w, "Usage: gox <command> [flags]")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Commands:")
	for _, c := range cmds {
		fmt.Fprintf(w, "  %-16s %s\n", c.name, c.summary)
	}
}

// errUsage marks invalid command-line usage (exit code 2).
var errUsage = errors.New("usage")

func usageErrorf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", errUsage, fmt.Sprintf(format, args...))
}

// newFlags returns a flag set that reports errors instead of exiting.
func newFlags(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet("gox "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	return fs
}

func parseFlags(fs *flag.FlagSet, args []string) error {
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return err
		}
		return fmt.Errorf("%w: %w", errUsage, err)
	}
	if fs.NArg() > 0 {
		return usageErrorf("unexpected arguments: %s", strings.Join(fs.Args(), " "))
	}
	return nil
}

// printProblems prints check problems and returns errFailed if there are any.
func printProblems(w io.Writer, title string, problems []string) error {
	if len(problems) == 0 {
		return nil
	}
	fmt.Fprintf(w, "%s: %d problem(s)\n", title, len(problems))
	for _, p := range problems {
		fmt.Fprintf(w, "  - %s\n", p)
	}
	return errFailed
}
