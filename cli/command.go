package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strings"

	"github.com/aurimasniekis/go-x/buildinfo"
	"github.com/aurimasniekis/go-x/health"
)

// Command is a named subcommand for [Dispatch].
type Command struct {
	// Name is the word that selects the command; it must be non-empty
	// and unique within one Dispatch.
	Name string
	// Summary is the one-line description shown by help.
	Summary string
	// Run executes the command with the arguments after its name.
	Run Func
}

// Dispatch returns a [Func] that runs the command named by the first
// argument, passing it the remaining arguments. With no argument, or an
// unknown one, it returns an error wrapping [ErrUsage] that lists the
// commands. "help", "-h" and "--help" print the list to stdout and return
// nil; the argument after "help" is ignored. Dispatch panics on an empty or duplicate name, or a nil Run.
func Dispatch(commands ...Command) Func {
	cmds := slices.Clone(commands)
	seen := map[string]bool{}
	for _, c := range cmds {
		if c.Name == "" || c.Run == nil || seen[c.Name] {
			panic(fmt.Sprintf("cli: invalid or duplicate command %q", c.Name))
		}
		seen[c.Name] = true
	}
	return func(ctx context.Context, args []string, stdout, stderr io.Writer) error {
		if len(args) == 0 {
			return fmt.Errorf("%w: missing command\n%s", ErrUsage, strings.TrimSuffix(listing(cmds), "\n"))
		}
		switch args[0] {
		case "help", "-h", "--help":
			if _, err := io.WriteString(stdout, listing(cmds)); err != nil {
				return fmt.Errorf("write help: %w", err)
			}
			return nil
		}
		for _, c := range cmds {
			if c.Name == args[0] {
				return c.Run(ctx, args[1:], stdout, stderr)
			}
		}
		return fmt.Errorf("%w: unknown command %q\n%s", ErrUsage, args[0], strings.TrimSuffix(listing(cmds), "\n"))
	}
}

func listing(cmds []Command) string {
	var b strings.Builder
	b.WriteString("commands:\n")
	for _, c := range cmds {
		fmt.Fprintf(&b, "  %-12s %s\n", c.Name, c.Summary)
	}
	return b.String()
}

// VersionCommand returns the "version" command: it prints info with
// [buildinfo.Print], as JSON with the -json flag.
func VersionCommand(info buildinfo.Info) Command {
	return Command{
		Name:    "version",
		Summary: "print version information (-json for JSON)",
		Run: func(_ context.Context, args []string, stdout, stderr io.Writer) error {
			fs := newFlagSet("version", stderr)
			asJSON := fs.Bool("json", false, "print JSON")
			if err := parse(fs, args, 0); err != nil {
				return flagResult(err)
			}
			return buildinfo.Print(stdout, info, *asJSON)
		},
	}
}

// HealthcheckCommand returns the "healthcheck" command, for container
// images without curl: it probes a URL with [health.Probe] and prints "ok"
// when the endpoint answers 2xx. The URL is the optional argument, then
// the -url flag, then defaultURL. -timeout bounds the probe (default
// [health.DefaultProbeTimeout]). An unhealthy endpoint is an error wrapping
// [health.ErrUnhealthy].
func HealthcheckCommand(defaultURL string) Command {
	return Command{
		Name:    "healthcheck",
		Summary: "probe a health endpoint and exit non-zero when unhealthy",
		Run: func(ctx context.Context, args []string, stdout, stderr io.Writer) error {
			fs := newFlagSet("healthcheck", stderr)
			url := fs.String("url", defaultURL, "endpoint to probe")
			timeout := fs.Duration("timeout", health.DefaultProbeTimeout, "probe timeout")
			if err := parse(fs, args, 1); err != nil {
				return flagResult(err)
			}
			target := *url
			if fs.NArg() == 1 {
				target = fs.Arg(0)
			}
			if target == "" {
				return fmt.Errorf("%w: healthcheck needs a URL", ErrUsage)
			}
			if *timeout <= 0 {
				return fmt.Errorf("%w: timeout must be positive", ErrUsage)
			}
			if err := (health.Prober{Timeout: *timeout}).Probe(ctx, target); err != nil {
				return err
			}
			if _, err := fmt.Fprintln(stdout, "ok"); err != nil {
				return fmt.Errorf("write result: %w", err)
			}
			return nil
		},
	}
}

// newFlagSet makes a flag set that reports to stderr and never exits.
func newFlagSet(name string, stderr io.Writer) *flag.FlagSet {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		_, _ = fmt.Fprintf(stderr, "Usage: %s [flags]\n", name)
		fs.PrintDefaults()
	}
	return fs
}

func parse(fs *flag.FlagSet, args []string, maxArgs int) error {
	if err := fs.Parse(args); err != nil {
		return fmt.Errorf("parse flags: %w", err)
	}
	if fs.NArg() > maxArgs {
		return fmt.Errorf("%w: unexpected argument %q", ErrUsage, fs.Arg(maxArgs))
	}
	return nil
}

// flagResult turns a flag parse outcome into a command result: -h is
// success, a parse failure (already printed by flag) is a usage exit that
// is not printed again.
func flagResult(err error) error {
	switch {
	case errors.Is(err, flag.ErrHelp):
		return nil
	case errors.Is(err, ErrUsage):
		return err
	}
	return &ExitError{Code: ExitUsage, Err: reported{}}
}
