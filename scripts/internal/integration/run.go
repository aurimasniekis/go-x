package integration

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Command is a program to run.
type Command struct {
	Dir string
	// Env is added to the environment of gox.
	Env    []string
	Args   []string
	Stdout io.Writer
	Stderr io.Writer
}

// Runner runs suites.
type Runner struct {
	// Root is the repository root.
	Root string
	// Out receives the test output and progress.
	Out io.Writer
	// Exec runs a program and returns an error if it fails.
	Exec func(ctx context.Context, c Command) error
	// Race runs the tests with the race detector.
	Race bool
}

// Timeouts: one test run, and removing containers after it.
const (
	testTimeout    = "15m"
	cleanupTimeout = time.Minute
)

// Run runs one suite and judges it. Every failure, a missing Docker engine
// included, is in the report. When the suite needs Docker, the containers,
// networks and volumes after the run must be the ones from before it (images
// are not compared), so the engine must not be in use by anything else.
func (r Runner) Run(ctx context.Context, s Suite) Report {
	var problems []string
	fail := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	env := []string{}
	var engine string
	var before map[string][]string
	var started []string
	// go test's stdout and stderr are copied concurrently.
	out := &syncWriter{w: r.Out}
	collector := NewCollector(out)

	prepare := func() bool {
		if !s.NeedsDocker() {
			return true
		}
		version, err := r.output(ctx, "docker", "version", "--format", "{{.Server.Version}}")
		if err != nil {
			fail("no Docker engine: %v", err)
			return false
		}
		engine = strings.TrimSpace(version)
		fmt.Fprintf(out, "Docker engine %s\n", engine)
		if !atLeast(engine, s.MinEngine) {
			fail("Docker engine %q is older than %s", engine, s.MinEngine)
			return false
		}
		for _, key := range slices.Sorted(maps.Keys(s.Images)) {
			if _, err := r.output(ctx, "docker", "pull", "--quiet", s.Images[key]); err != nil {
				fail("pull %s: %v", s.Images[key], err)
				return false
			}
			env = append(env, key+"="+s.Images[key])
		}
		for _, key := range slices.Sorted(maps.Keys(s.Containers)) {
			if _, err := r.output(ctx, "docker", "pull", "--quiet", s.Containers[key]); err != nil {
				fail("pull %s: %v", s.Containers[key], err)
				return false
			}
		}
		snapshot, err := r.snapshot(ctx)
		if err != nil {
			fail("list Docker objects: %v", err)
			return false
		}
		before = snapshot
		for _, key := range slices.Sorted(maps.Keys(s.Containers)) {
			name := "gox-it-" + strings.ToLower(rand.Text()[:10])
			started = append(started, name) // also when run fails: it may have created it
			if _, err := r.output(ctx, "docker", "run", "--detach", "--name", name, s.Containers[key], "sleep", "3600"); err != nil {
				fail("start a container from %s: %v", s.Containers[key], err)
				return false
			}
			env = append(env, key+"="+name)
		}
		return true
	}

	if prepare() {
		args := []string{"go", "test", "-json", "-count=1", "-tags=integration", "-timeout=" + testTimeout, "-run=" + s.Run}
		if r.Race {
			args = append(args, "-race")
		}
		err := r.Exec(ctx, Command{
			Dir: filepath.Join(r.Root, filepath.FromSlash(s.Module)), Env: env,
			Args: append(args, "./..."), Stdout: collector, Stderr: out,
		})
		if err != nil {
			fail("go test: %v", err)
		}
	}

	// Clean up even when ctx was canceled.
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), cleanupTimeout)
	defer cancel()
	for _, name := range started {
		if _, err := r.output(cleanup, "docker", "rm", "--force", "--volumes", name); err != nil {
			fail("remove container %s: %v", name, err)
		}
	}
	if before != nil {
		after, err := r.snapshot(cleanup)
		if err != nil {
			fail("list Docker objects: %v", err)
		} else {
			problems = append(problems, difference(before, after)...)
		}
	}

	report := collector.Report(s.Require)
	report.Engine = engine
	report.Problems = append(problems, report.Problems...)
	return report
}

// engineVersion reads the major and minor number of a version.
func engineVersion(v string) (n [2]int, ok bool) {
	major, rest, found := strings.Cut(v, ".")
	if !found {
		return n, false
	}
	end := strings.IndexFunc(rest, func(r rune) bool { return r < '0' || r > '9' })
	if end < 0 {
		end = len(rest)
	}
	var err error
	if n[0], err = strconv.Atoi(major); err != nil {
		return n, false
	}
	if n[1], err = strconv.Atoi(rest[:end]); err != nil {
		return n, false
	}
	return n, true
}

// atLeast reports whether version is minimum or newer; a version that cannot
// be read is not.
func atLeast(version, minimum string) bool {
	have, ok := engineVersion(version)
	want, _ := engineVersion(minimum)
	return ok && slices.Compare(have[:], want[:]) >= 0
}

type syncWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (s *syncWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// output runs a program and returns its standard output; the error carries
// what it printed to standard error.
func (r Runner) output(ctx context.Context, args ...string) (string, error) {
	var out, errOut strings.Builder
	if err := r.Exec(ctx, Command{Dir: r.Root, Args: args, Stdout: &out, Stderr: &errOut}); err != nil {
		return "", fmt.Errorf("%w: %s", err, strings.TrimSpace(errOut.String()))
	}
	return out.String(), nil
}

// snapshot lists the Docker objects that tests must not leave behind.
func (r Runner) snapshot(ctx context.Context) (map[string][]string, error) {
	out := map[string][]string{}
	for kind, args := range map[string][]string{
		"container": {"docker", "ps", "--all", "--quiet", "--no-trunc"},
		"network":   {"docker", "network", "ls", "--quiet", "--no-trunc"},
		"volume":    {"docker", "volume", "ls", "--quiet"},
	} {
		s, err := r.output(ctx, args...)
		if err != nil {
			return nil, err
		}
		out[kind] = strings.Fields(s)
	}
	return out, nil
}

func difference(before, after map[string][]string) []string {
	var problems []string
	for _, kind := range slices.Sorted(maps.Keys(before)) {
		for _, id := range after[kind] {
			if !slices.Contains(before[kind], id) {
				problems = append(problems, fmt.Sprintf("%s left behind: %s", kind, id))
			}
		}
		for _, id := range before[kind] {
			if !slices.Contains(after[kind], id) {
				problems = append(problems, fmt.Sprintf("%s disappeared during the run: %s", kind, id))
			}
		}
	}
	return problems
}
