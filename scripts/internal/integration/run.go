package integration

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"path/filepath"
	"runtime"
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
	// Dataplane selects the dataplane of a cluster suite; empty is the
	// suite's first.
	Dataplane string
	// Fetch downloads a file; nil uses HTTPS.
	Fetch func(ctx context.Context, url string) ([]byte, error)
	// Platform is "os/arch"; empty is the one gox runs on.
	Platform string
}

func (r Runner) platform() string {
	if r.Platform != "" {
		return r.Platform
	}
	return runtime.GOOS + "/" + runtime.GOARCH
}

// maxDownload bounds a downloaded file.
const maxDownload = 200 << 20

func (r Runner) fetch(ctx context.Context, url string) ([]byte, error) {
	if r.Fetch != nil {
		return r.Fetch(ctx, url)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return nil, fmt.Errorf("request: %w", err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, fmt.Errorf("get: %w", err)
	}
	defer resp.Body.Close() //nolint:errcheck // Nothing to do about it after reading.
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("%w: %s", errStatus, resp.Status)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxDownload))
	if err != nil {
		return nil, fmt.Errorf("read: %w", err)
	}
	return data, nil
}

var errStatus = errors.New("integration: unexpected HTTP status")

// Timeouts: one test run, and removing containers after it.
const (
	testTimeout    = "15m"
	cleanupTimeout = time.Minute
)

// Run runs one suite and judges it. Every failure, a missing Docker engine
// included, is in the report. When the suite needs Docker, the containers,
// networks and volumes after the run must be the ones from before it (images
// are not compared), so the engine must not be in use by anything else.
//
// A suite with a cluster gets a kind cluster of its own, which is removed
// after the run, also after a failure or when ctx ends. Its images are compared
// too: none may be left.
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
	r.Out = out
	var kc *cluster
	var dataplane string
	var hostImages []string // before the run, for a cluster suite
	setup := ctx
	if s.Cluster != nil {
		dataplane = r.Dataplane
		if dataplane == "" {
			dataplane = s.Cluster.Dataplanes[0]
		}
		var cancelSetup context.CancelFunc
		setup, cancelSetup = context.WithTimeout(ctx, clusterTimeout)
		defer cancelSetup()
	}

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
		if s.Cluster != nil {
			if !slices.Contains(s.Cluster.Dataplanes, dataplane) {
				fail("the suite has no dataplane %q", dataplane)
				return false
			}
			// Before anything is pulled: images are compared too.
			images, err := r.images(ctx)
			if err != nil {
				fail("list Docker objects: %v", err)
				return false
			}
			if kc, err = r.newCluster(ctx, s, dataplane); err != nil {
				fail("%v", err)
				return false
			}
			hostImages = images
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
		if hostImages != nil {
			snapshot["image"] = hostImages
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
		if kc != nil {
			clusterEnv, err := kc.start(ctx)
			if err != nil {
				fail("set up the cluster: %v", err)
				return false
			}
			env = append(env, clusterEnv...)
		}
		return true
	}

	if s.Module == ToolingModule {
		env = append(env, "GOWORK=off")
	}
	ctx, parent := setup, ctx
	if prepare() {
		args := []string{"go", "test", "-json", "-count=1", "-tags=integration", "-timeout=" + s.Cluster.testTimeout(), "-run=" + s.Run}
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

	report := collector.Report(s.Require)
	if errors.Is(ctx.Err(), context.DeadlineExceeded) && parent.Err() == nil {
		fail("the suite did not finish within %s", clusterTimeout)
	}

	// Collecting logs and removing have their own time each, so that neither a
	// hanging kubectl nor an interrupted run leaves the cleanup without any.
	if kc != nil {
		kc.abandoned = ctx.Err() != nil
		if len(problems) > 0 || !report.OK() {
			diagnose, cancel := context.WithTimeout(context.WithoutCancel(ctx), diagnoseTimeout)
			kc.diagnose(diagnose, out)
			cancel()
		}
	}

	// Clean up even when ctx was canceled.
	limit := cleanupTimeout
	if kc != nil {
		limit = clusterCleanupTimeout
	}
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	defer cancel()
	if kc != nil {
		problems = append(problems, kc.remove(cleanup)...)
	}
	for _, name := range started {
		if _, err := r.output(cleanup, "docker", "rm", "--force", "--volumes", name); err != nil {
			fail("remove container %s: %v", name, err)
		}
	}
	if before != nil {
		after, err := r.snapshot(cleanup)
		if err == nil && before["image"] != nil {
			after["image"], err = r.images(cleanup)
		}
		if err != nil {
			fail("list Docker objects: %v", err)
		} else {
			problems = append(problems, difference(before, after)...)
		}
	}

	report.Engine = engine
	report.Dataplane = dataplane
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

// images lists the images of the engine.
func (r Runner) images(ctx context.Context) ([]string, error) {
	s, err := r.output(ctx, "docker", "image", "ls", "--all", "--quiet", "--no-trunc")
	if err != nil {
		return nil, err
	}
	return append([]string{}, strings.Fields(s)...), nil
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
