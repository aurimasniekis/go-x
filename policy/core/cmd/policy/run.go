package main

import (
	"context"
	"encoding/json/jsontext"
	"encoding/json/v2"
	"errors"
	"flag"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/policy/core"
	"github.com/aurimasniekis/go-x/policy/core/internal/printable"
	"github.com/aurimasniekis/go-x/policy/core/policytest"
)

// The exit codes. They are part of the command's interface.
const (
	exitOK         = 0 // valid, permitted, all tests passed or no difference
	exitNo         = 1 // not permitted, a test failed, coverage too low or the sets differ
	exitUsage      = 2 // unknown command or flag, wrong number of arguments
	exitInvalid    = 3 // a file cannot be read or used, or the policies do not compile
	exitEvaluation = 4 // no decision: indeterminate or invalid input
)

const usage = `usage: policy <command> [flags] <arguments>

  validate SET              check that the policies of a set file compile; a
                            problem is printed as file:line:column: message
  evaluate SET INPUT        decide one input; prints the decision as JSON
  explain  SET INPUT        decide one input and say how
  test     SET TESTS...     run test files
  compare  BEFORE AFTER TESTS...
                            decide the cases of test files with two sets
  help                      print this text

Flags, before the arguments:
  -now TIME        evaluate, explain, test, compare: "now" as RFC 3339, for
                   cases without one
  -handle TYPE     evaluate, explain: an obligation type the caller carries
                   out; repeatable
  -json            explain, test, compare: print JSON
  -min-coverage N  test: fail unless N percent of the rules matched a case; a
                   set without enabled rules fails for any N above 0

INPUT and one TESTS file may be "-" for standard input, read as YAML, which
JSON is too. Other files are JSON if named .json and YAML otherwise.

A set file:

  apiVersion: policy/set/v1
  schema: input-schema.yaml          # or "dynamic: true"
  functions: [glob]                  # standard functions, optional
  obligations:
    credential.use:
      merge: repeat                  # or single
      parameters:
        type: object
        fields: {reference: {type: string, required: true}}
  results: {}                        # name: {parameters: <schema>}
  limits: {}                         # max_steps and the other engine limits
  layers:
    - {name: project, mode: grant, policies: ["project/*.yaml"]}

A set needs at least one layer. Paths are relative to the set file and cannot
leave its directory with "..". Functions of an application are not available.

Line breaks, control characters and invisible characters in text from files and
input are printed as escapes such as \n or \u202e.

Exit codes:
  0  valid; permitted; all tests passed; no difference
  1  not permitted; a test failed or coverage is too low; the sets differ
  2  wrong usage
  3  a file cannot be read or used, or the policies do not compile
  4  no decision: indeterminate or invalid input

evaluate and explain exit 0 only for a decision an enforcer could act on: effect
allow with every obligation named by -handle, or typed results.
`

// command is one run.
type command struct {
	stdin          io.Reader
	stdout, stderr io.Writer

	now         time.Time
	handled     []string
	json        bool
	minCoverage int
}

var errUsage = errors.New("wrong usage")

// run is the command without the process around it.
func run(ctx context.Context, args []string, stdin io.Reader, stdout, stderr io.Writer) int {
	c := &command{stdin: stdin, stdout: stdout, stderr: stderr}
	if len(args) == 0 {
		c.raw(stderr, usage)
		return exitUsage
	}
	name := args[0]
	if name == "help" || name == "-h" || name == "--help" {
		c.raw(stdout, usage)
		return exitOK
	}
	flags := flag.NewFlagSet(name, flag.ContinueOnError)
	flags.SetOutput(io.Discard)
	now := func() {
		flags.Func("now", "", func(s string) error {
			t, err := time.Parse(time.RFC3339Nano, s)
			c.now = t
			return err //nolint:wrapcheck // flag adds the context
		})
	}
	handle := func() {
		flags.Func("handle", "", func(s string) error { c.handled = append(c.handled, s); return nil })
	}
	asJSON := func() { flags.BoolVar(&c.json, "json", false, "") }

	var (
		do           func(context.Context, []string) (int, error)
		least, most  = 2, 2
		unlimitedArg = int(^uint(0) >> 1)
	)
	switch name {
	case "validate":
		do, least, most = c.validate, 1, 1
	case "evaluate":
		do = c.evaluate
		now()
		handle()
	case "explain":
		do = c.explain
		now()
		handle()
		asJSON()
	case "test":
		do, most = c.test, unlimitedArg
		now()
		asJSON()
		flags.IntVar(&c.minCoverage, "min-coverage", 0, "")
	case "compare":
		do, least, most = c.compare, 3, unlimitedArg
		now()
		asJSON()
	default:
		c.say(stderr, "policy: unknown command \"%s\"\n", name)
		c.raw(stderr, usage)
		return exitUsage
	}
	if err := flags.Parse(args[1:]); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			c.raw(stdout, usage)
			return exitOK
		}
		c.say(stderr, "policy %s: %v\n", name, err)
		return exitUsage
	}
	rest := flags.Args()
	if len(rest) < least || len(rest) > most || c.minCoverage < 0 || c.minCoverage > 100 {
		c.say(stderr, "policy %s: wrong arguments; see \"policy help\"\n", name)
		return exitUsage
	}
	code, err := do(ctx, rest)
	if err != nil {
		c.say(stderr, "policy %s: %v\n", name, err)
		if errors.Is(err, errUsage) {
			return exitUsage
		}
		return exitInvalid
	}
	return code
}

// say writes a message. Arguments other than numbers may hold text from files
// or input, so each is escaped: only format can break a line.
func (c *command) say(w io.Writer, format string, args ...any) {
	for i, a := range args {
		if _, number := a.(int); !number {
			args[i] = printable.Text(fmt.Sprint(a))
		}
	}
	c.raw(w, fmt.Sprintf(format, args...))
}

// raw writes text that is already safe to show. There is nowhere to report a
// failed write to.
func (c *command) raw(w io.Writer, text string) {
	_, _ = io.WriteString(w, text)
}

func (c *command) print(v any) error {
	b, err := json.Marshal(v, json.Deterministic(true), jsontext.WithIndent("  "))
	if err != nil {
		return fmt.Errorf("encode: %w", err)
	}
	if _, err := fmt.Fprintf(c.stdout, "%s\n", printable.JSON(b)); err != nil {
		return fmt.Errorf("write: %w", err)
	}
	return nil
}

func (c *command) clock() time.Time {
	if c.now.IsZero() {
		return time.Now()
	}
	return c.now
}

// problems prints one line for each problem: file:line:column, the place in the
// file and what is wrong.
func (c *command) problems(list []policy.Problem) {
	for _, p := range list {
		where := p.Document
		if p.Line > 0 && !p.InExpression {
			where += ":" + strconv.Itoa(p.Line)
			if p.Column > 0 {
				where += ":" + strconv.Itoa(p.Column)
			}
		}
		if p.Path != "" {
			where += ": " + p.Path
		}
		if p.InExpression {
			where += ": line " + strconv.Itoa(p.Line) + ", column " + strconv.Itoa(p.Column) + " of the expression"
		}
		c.say(c.stderr, "%s: %s\n", where, p.Message)
	}
}

func (c *command) validate(ctx context.Context, args []string) (int, error) {
	p, err := load(ctx, args[0])
	if err != nil {
		if found := policy.Problems(err); len(found) > 0 && found[0].Document != "" {
			c.problems(found)
			return exitInvalid, nil
		}
		return 0, err
	}
	c.say(c.stdout, "valid: %s\n", p.Revision())
	return exitOK, nil
}

// input loads the set and the input of evaluate and explain.
func (c *command) input(ctx context.Context, args []string) (*policy.Program, any, error) {
	p, err := load(ctx, args[0])
	if err != nil {
		return nil, nil, err
	}
	var in map[string]any
	if err := readDocument(args[1], c.stdin, &in); err != nil {
		return nil, nil, err
	}
	return p, in, nil
}

// verdict is the exit code of one decision.
func (c *command) verdict(d policy.Decision, err error) int {
	switch {
	case err != nil:
		c.say(c.stderr, "%v\n", err)
		return exitEvaluation
	case len(d.Results) > 0:
		return exitOK
	}
	if err := d.Permit(c.handled...); err != nil {
		c.say(c.stderr, "%v\n", err)
		return exitNo
	}
	return exitOK
}

func (c *command) evaluate(ctx context.Context, args []string) (int, error) {
	p, in, err := c.input(ctx, args)
	if err != nil {
		return 0, err
	}
	d, err := p.Evaluate(ctx, in, policy.At(c.clock()))
	if werr := c.print(d); werr != nil {
		return 0, werr
	}
	return c.verdict(d, err), nil
}

func (c *command) explain(ctx context.Context, args []string) (int, error) {
	p, in, err := c.input(ctx, args)
	if err != nil {
		return 0, err
	}
	d, trace, err := p.Explain(ctx, in, policy.At(c.clock()))
	if c.json {
		if werr := c.print(trace); werr != nil {
			return 0, werr
		}
	} else {
		c.raw(c.stdout, trace.Text()) // Text escapes names and values itself
	}
	return c.verdict(d, err), nil
}

func (c *command) test(ctx context.Context, args []string) (int, error) {
	p, err := load(ctx, args[0])
	if err != nil {
		return 0, err
	}
	suite, err := loadCases(args[1:], c.stdin)
	if err != nil {
		return 0, err
	}
	report, err := policytest.Run(ctx, p, suite, policytest.WithClock(c.clock))
	if err != nil {
		return 0, fmt.Errorf("run: %w", err)
	}
	percent := report.Coverage.Percent()
	if c.json {
		if err := c.print(report); err != nil {
			return 0, err
		}
	} else {
		for _, f := range report.Failures {
			c.say(c.stdout, "FAIL %s: %s\n", f.Case, strings.Join(f.Problems, "; "))
		}
		for _, r := range report.Coverage.Uncovered() {
			rule := r.Rule
			if rule == "" {
				rule = "(default)"
			}
			c.say(c.stdout, "not covered: %s/%s/%s\n", r.Layer, r.Policy, rule)
		}
		c.say(c.stdout, "%d cases, %d failed, %d%% of rules covered\n", report.Total, len(report.Failures), percent)
	}
	// Percent is 100 without an enabled rule, which is no coverage to pass on.
	if c.minCoverage > 0 && !slices.ContainsFunc(report.Coverage, func(r policytest.RuleCoverage) bool { return !r.Disabled }) {
		c.say(c.stderr, "-min-coverage: the set has no enabled rule or default to cover\n")
		return exitNo, nil
	}
	if percent < c.minCoverage {
		c.say(c.stderr, "coverage %d%% is below %d%%\n", percent, c.minCoverage)
		return exitNo, nil
	}
	if !report.Passed() {
		return exitNo, nil
	}
	return exitOK, nil
}

func (c *command) compare(ctx context.Context, args []string) (int, error) {
	before, err := load(ctx, args[0])
	if err != nil {
		return 0, err
	}
	after, err := load(ctx, args[1])
	if err != nil {
		return 0, err
	}
	suite, err := loadCases(args[2:], c.stdin)
	if err != nil {
		return 0, err
	}
	diff, err := policytest.Compare(ctx, before, after, suite.Cases, policytest.WithClock(c.clock))
	if err != nil {
		return 0, fmt.Errorf("compare: %w", err)
	}
	if c.json {
		if err := c.print(diff); err != nil {
			return 0, err
		}
	} else {
		c.text(diff)
	}
	if !diff.Equal() {
		return exitNo, nil
	}
	return exitOK, nil
}

func (c *command) text(diff policytest.Comparison) {
	for _, l := range []struct {
		title string
		list  []policytest.Difference
	}{
		{"newly allowed", diff.NewlyAllowed},
		{"newly needing approval", diff.NewlyApproval},
		{"newly denied", diff.NewlyDenied},
		{"obligations changed", diff.ObligationsChanged},
		{"results changed", diff.ResultsChanged},
		{"newly failing", diff.NewlyFailing},
		{"no longer failing", diff.NoLongerFailing},
	} {
		for i := range l.list {
			d := &l.list[i]
			c.say(c.stdout, "%s: %s (%s -> %s)\n", l.title, d.Case, d.Before, d.After)
			for _, o := range d.Removed {
				c.say(c.stdout, "  - %s %v\n", o.Type, o.Parameters)
			}
			for _, o := range d.Added {
				c.say(c.stdout, "  + %s %v\n", o.Type, o.Parameters)
			}
		}
	}
	c.say(c.stdout, "%d cases, %d differ\n", diff.Total, diff.Different)
}
