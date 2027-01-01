package integration

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"strings"
)

// Status is the verdict on one test.
type Status string

// The verdicts. Only Verified is good.
const (
	Verified    Status = "verified"
	Failed      Status = "failed"
	NotVerified Status = "not verified"
)

// Result is the verdict on one test, or on a package that failed or ran
// nothing (then Test is empty).
type Result struct {
	Package string
	Test    string
	Status  Status
	Note    string
}

// Report is the outcome of a suite.
type Report struct {
	Results []Result
	// Problems are failures that belong to no test, such as a missing
	// engine or a container left behind.
	Problems []string
	// Engine is the version of the Docker engine that was tested, if any.
	Engine string
	// Dataplane is the one of the suite's cluster, if it has one.
	Dataplane string
}

// OK reports whether every result is verified, there is at least one and
// nothing else went wrong.
func (r Report) OK() bool {
	return len(r.Problems) == 0 && len(r.Results) > 0 &&
		!slices.ContainsFunc(r.Results, func(res Result) bool { return res.Status != Verified })
}

// Markdown renders the report as a table under title.
func (r Report) Markdown(title string) string {
	var b strings.Builder
	verdict := Verified
	if !r.OK() {
		verdict = NotVerified
		if slices.ContainsFunc(r.Results, func(res Result) bool { return res.Status == Failed }) {
			verdict = Failed
		}
	}
	fmt.Fprintf(&b, "### %s: %s\n\n", title, verdict)
	if r.Engine != "" {
		fmt.Fprintf(&b, "Docker engine %s\n\n", cell(r.Engine))
	}
	if r.Dataplane != "" {
		fmt.Fprintf(&b, "Dataplane %s\n\n", cell(r.Dataplane))
	}
	if len(r.Results) > 0 {
		b.WriteString("| Test | Result | Note |\n| ---- | ------ | ---- |\n")
		for _, res := range r.Results {
			name := res.Test
			if name == "" {
				name = "package " + res.Package
			}
			fmt.Fprintf(&b, "| `%s` | %s | %s |\n", cell(name), res.Status, cell(res.Note))
		}
	}
	for _, p := range r.Problems {
		fmt.Fprintf(&b, "\n- %s\n", p)
	}
	return b.String()
}

func cell(s string) string {
	return strings.NewReplacer("|", "\\|", "`", "'", "\n", " ").Replace(s)
}

// event is the part of a `go test -json` event that is used.
type event struct {
	Action  string
	Package string
	Test    string
	Output  string
}

type testKey struct{ pkg, test string }

// Collector reads a `go test -json` stream written to it, copies the test
// output to out and judges the tests. It is not safe for concurrent use.
type Collector struct {
	out      io.Writer
	buf      []byte
	order    []testKey
	tests    map[testKey]Status // "" until the test ends
	packages map[string]string  // package to its last terminal action
}

// NewCollector returns a Collector that copies the test output to out.
func NewCollector(out io.Writer) *Collector {
	return &Collector{out: out, tests: map[testKey]Status{}, packages: map[string]string{}}
}

// Write takes the next piece of the stream. It never fails.
func (c *Collector) Write(p []byte) (int, error) {
	c.buf = append(c.buf, p...)
	for {
		line, rest, found := bytes.Cut(c.buf, []byte("\n"))
		if !found {
			return len(p), nil
		}
		c.line(line)
		c.buf = rest
	}
}

func (c *Collector) line(line []byte) {
	var e event
	if err := json.Unmarshal(line, &e); err != nil || e.Action == "" {
		fmt.Fprintf(c.out, "%s\n", line)
		return
	}
	if e.Output != "" {
		_, _ = io.WriteString(c.out, e.Output)
	}
	var status Status
	switch e.Action {
	case "pass":
		status = Verified
	case "fail":
		status = Failed
	case "skip":
		status = NotVerified
	case "run":
	default:
		return
	}
	if e.Test == "" {
		if e.Package != "" && status != "" {
			c.packages[e.Package] = e.Action
		}
		return
	}
	k := testKey{e.Package, e.Test}
	if _, ok := c.tests[k]; !ok {
		c.order = append(c.order, k)
		if _, ok := c.packages[e.Package]; !ok {
			c.packages[e.Package] = ""
		}
	}
	c.tests[k] = status
}

// Report judges what was read. require names tests that must be present.
func (c *Collector) Report(require []string) Report {
	if len(c.buf) > 0 {
		c.line(c.buf)
		c.buf = nil
	}
	var r Report
	seen := map[string]bool{}
	tests := map[string]int{}
	failed := map[string]bool{}
	for _, k := range c.order {
		res := Result{Package: k.pkg, Test: k.test, Status: c.tests[k]}
		switch res.Status {
		case NotVerified:
			res.Note = "skipped"
		case "":
			res.Status, res.Note = Failed, "did not finish"
		case Verified, Failed:
		}
		seen[k.test] = true
		tests[k.pkg]++
		failed[k.pkg] = failed[k.pkg] || res.Status == Failed
		r.Results = append(r.Results, res)
	}
	packages := make([]string, 0, len(c.packages))
	for p := range c.packages {
		packages = append(packages, p)
	}
	slices.Sort(packages)
	for _, p := range packages {
		switch {
		case c.packages[p] == "fail" && !failed[p]:
			r.Results = append(r.Results, Result{Package: p, Status: Failed, Note: "the package failed outside its tests"})
		case c.packages[p] == "" && !failed[p]:
			r.Results = append(r.Results, Result{Package: p, Status: Failed, Note: "the package did not finish"})
		}
	}
	for _, name := range require {
		if !seen[name] {
			r.Results = append(r.Results, Result{Test: name, Status: NotVerified, Note: "required test did not run"})
		}
	}
	if len(c.order) == 0 {
		r.Problems = append(r.Problems, "no test ran")
	}
	return r
}
