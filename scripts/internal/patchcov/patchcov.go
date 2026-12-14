// Package patchcov measures test coverage of the lines a change adds:
// statements in changed lines of non-test Go files, according to Go cover
// profiles. It complements per-module coverage reports with a threshold
// that applies to new code only.
package patchcov

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"os"
	"slices"
	"strconv"
	"strings"

	"github.com/aurimasniekis/go-x/scripts/internal/repo"
)

// block is one statement block of a cover profile.
type block struct {
	startLine, endLine int
	count              int
}

// Profiles maps a repository-relative file to its statement blocks.
type Profiles map[string][]block

// ParseProfiles reads Go cover profiles. Import paths under root are mapped
// to repository-relative paths; other files, and the files of examples/, are
// ignored.
func ParseProfiles(root string, readers ...io.Reader) (Profiles, error) {
	p := Profiles{}
	for _, r := range readers {
		sc := bufio.NewScanner(r)
		for sc.Scan() {
			line := sc.Text()
			if line == "" || strings.HasPrefix(line, "mode:") {
				continue
			}
			// file.go:12.3,14.5 2 1
			fileAndRange, rest, ok := strings.Cut(line, ":")
			if !ok {
				return nil, fmt.Errorf("bad profile line %q", line)
			}
			fields := strings.Fields(rest)
			if len(fields) != 3 {
				return nil, fmt.Errorf("bad profile line %q", line)
			}
			start, end, ok := strings.Cut(fields[0], ",")
			if !ok {
				return nil, fmt.Errorf("bad profile range %q", line)
			}
			startLine, err1 := strconv.Atoi(strings.Split(start, ".")[0])
			endLine, err2 := strconv.Atoi(strings.Split(end, ".")[0])
			count, err3 := strconv.Atoi(fields[2])
			if err1 != nil || err2 != nil || err3 != nil {
				return nil, fmt.Errorf("bad profile numbers %q", line)
			}
			rel, ok := strings.CutPrefix(fileAndRange, root+"/")
			if !ok || strings.HasPrefix(rel, repo.ExamplesDir+"/") {
				continue // not ours, or an example: demos are exempt from the patch threshold
			}
			p[rel] = append(p[rel], block{startLine: startLine, endLine: endLine, count: count})
		}
		if err := sc.Err(); err != nil {
			return nil, fmt.Errorf("read profile: %w", err)
		}
	}
	return p, nil
}

// ChangedLines maps a repository-relative file to the line numbers the
// change adds or modifies in the new version.
type ChangedLines map[string][]int

// ParseDiff reads unified diff output produced with -U0 and returns the
// added lines of non-test Go files.
func ParseDiff(r io.Reader) (ChangedLines, error) {
	changed := ChangedLines{}
	file := ""
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)
	for sc.Scan() {
		line := sc.Text()
		switch {
		case strings.HasPrefix(line, "+++ "):
			file = ""
			name := strings.TrimPrefix(line, "+++ ")
			if rel, ok := strings.CutPrefix(name, "b/"); ok && strings.HasSuffix(rel, ".go") && !strings.HasSuffix(rel, "_test.go") {
				file = rel
			}
		case strings.HasPrefix(line, "@@ ") && file != "":
			// @@ -a,b +c,d @@
			fields := strings.Fields(line)
			if len(fields) < 3 || !strings.HasPrefix(fields[2], "+") {
				return nil, fmt.Errorf("bad hunk header %q", line)
			}
			startStr, countStr, hasCount := strings.Cut(strings.TrimPrefix(fields[2], "+"), ",")
			start, err := strconv.Atoi(startStr)
			if err != nil {
				return nil, fmt.Errorf("bad hunk header %q", line)
			}
			n := 1
			if hasCount {
				if n, err = strconv.Atoi(countStr); err != nil {
					return nil, fmt.Errorf("bad hunk header %q", line)
				}
			}
			for i := range n {
				changed[file] = append(changed[file], start+i)
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("read diff: %w", err)
	}
	return changed, nil
}

// FileResult is the patch coverage of one file.
type FileResult struct {
	File      string
	Covered   int
	Uncovered []int // uncovered changed line numbers
}

// Result is the patch coverage of a change.
type Result struct {
	Files []FileResult
}

// Totals returns covered and coverable changed lines.
func (r Result) Totals() (covered, total int) {
	for _, f := range r.Files {
		covered += f.Covered
		total += f.Covered + len(f.Uncovered)
	}
	return covered, total
}

// Percent returns the coverage percentage, or 100 when nothing changed
// that contains statements.
func (r Result) Percent() float64 {
	covered, total := r.Totals()
	if total == 0 {
		return 100
	}
	return 100 * float64(covered) / float64(total)
}

// Compute intersects changed lines with profile blocks. A changed line is
// coverable if a statement block spans it, and covered if every block
// spanning it ran at least once.
func Compute(p Profiles, changed ChangedLines) Result {
	var res Result
	files := make([]string, 0, len(changed))
	for f := range changed {
		files = append(files, f)
	}
	slices.Sort(files)
	for _, f := range files {
		blocks, ok := p[f]
		if !ok {
			continue
		}
		fr := FileResult{File: f}
		for _, line := range changed[f] {
			coverable, covered := false, true
			for _, b := range blocks {
				if line >= b.startLine && line <= b.endLine {
					coverable = true
					if b.count == 0 {
						covered = false
					}
				}
			}
			switch {
			case !coverable:
			case covered:
				fr.Covered++
			default:
				fr.Uncovered = append(fr.Uncovered, line)
			}
		}
		if fr.Covered+len(fr.Uncovered) > 0 {
			res.Files = append(res.Files, fr)
		}
	}
	return res
}

// Run computes patch coverage of the changes between base and HEAD for
// the given cover profile files.
func Run(ctx context.Context, root, importRoot, base string, profiles []string) (Result, error) {
	readers := make([]io.Reader, 0, len(profiles))
	for _, path := range profiles {
		data, err := os.ReadFile(path)
		if err != nil {
			return Result{}, fmt.Errorf("read profile: %w", err)
		}
		readers = append(readers, bytes.NewReader(data))
	}
	p, err := ParseProfiles(importRoot, readers...)
	if err != nil {
		return Result{}, err
	}
	mergeBase, err := repo.Git(ctx, root, "merge-base", base, "HEAD")
	if err != nil {
		return Result{}, err
	}
	diff, err := repo.Git(ctx, root, "diff", "-U0", "--no-color", "--no-ext-diff", mergeBase, "--", "*.go")
	if err != nil {
		return Result{}, err
	}
	changed, err := ParseDiff(strings.NewReader(diff))
	if err != nil {
		return Result{}, err
	}
	return Compute(p, changed), nil
}

// Markdown renders the result as a report with the threshold verdict.
func Markdown(r Result, threshold float64) string {
	var b strings.Builder
	_, total := r.Totals()
	icon := "✅"
	if r.Percent() < threshold {
		icon = "❌"
	}
	fmt.Fprintf(&b, "## Patch coverage\n\n%s **%.1f%%** of %d changed statement line(s) covered (threshold %.0f%%).\n", icon, r.Percent(), total, threshold)
	if total == 0 {
		return b.String()
	}
	b.WriteString("\n| File | Covered | Uncovered lines |\n| ---- | ------- | --------------- |\n")
	for _, f := range r.Files {
		fmt.Fprintf(&b, "| `%s` | %d/%d | %s |\n", f.File, f.Covered, f.Covered+len(f.Uncovered), ranges(f.Uncovered))
	}
	return b.String()
}

// ranges formats sorted line numbers as "3-5, 9".
func ranges(lines []int) string {
	if len(lines) == 0 {
		return "—"
	}
	var parts []string
	start, prev := lines[0], lines[0]
	flush := func() {
		if start == prev {
			parts = append(parts, strconv.Itoa(start))
		} else {
			parts = append(parts, fmt.Sprintf("%d-%d", start, prev))
		}
	}
	for _, l := range lines[1:] {
		if l == prev+1 {
			prev = l
			continue
		}
		flush()
		start, prev = l, l
	}
	flush()
	return strings.Join(parts, ", ")
}
