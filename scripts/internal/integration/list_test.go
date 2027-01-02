package integration_test

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/scripts/internal/integration"
	"github.com/aurimasniekis/go-x/scripts/internal/repo"
	"github.com/aurimasniekis/go-x/scripts/internal/repotest"
)

const digest = "@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e"

func TestLoadRefuses(t *testing.T) {
	t.Parallel()
	const ok = `"module":"ulid","suite":"docker","run":"^TestIntegration","require":["TestIntegration"]`
	tests := []struct{ name, list, want string }{
		{"tag only", `{"suites":[{` + ok + `,"images":{"I":"alpine:3"}}]}`, "not pinned by digest"},
		{"container tag only", `{"suites":[{` + ok + `,"containers":{"C":"alpine:latest"}}]}`, "not pinned by digest"},
		{"short digest", `{"suites":[{` + ok + `,"images":{"I":"alpine@sha256:abc"}}]}`, "not pinned by digest"},
		{"option as image", `{"suites":[{` + ok + `,"images":{"I":"--privileged` + digest + `"}}]}`, "not pinned by digest"},
		{"bad env name", `{"suites":[{` + ok + `,"images":{"a=b":"alpine` + digest + `"}}]}`, "not an environment variable"},
		{"image and container", `{"suites":[{` + ok + `,"images":{"I":"a` + digest + `"},"containers":{"I":"a` + digest + `"}}]}`, "both an image and a container"},
		{"twice", `{"suites":[{` + ok + `},{` + ok + `}]}`, "listed twice"},
		{"unknown module", `{"suites":[{"module":"nope","suite":"a","run":"x","require":["x"]}]}`, "unknown module"},
		{"no minimum engine", `{"suites":[{` + ok + `,"docker":true}]}`, "min_engine"},
		{"bad minimum engine", `{"suites":[{` + ok + `,"docker":true,"min_engine":"28"}]}`, "min_engine"},
		{"nothing required", `{"suites":[{"module":"ulid","suite":"a","run":"x"}]}`, "require must name"},
		{"bad suite and run", `{"suites":[{"module":"ulid","suite":"A b","run":"(","require":["x"]}]}`, "run must be"},
		{"unknown field", `{"suites":[{` + ok + `,"optional":true}]}`, "unknown field"},
		{"no suites", `{"suites":[]}`, "no suites"},
		{"cluster without pins", `{"suites":[{` + ok + `,"min_engine":"28.0","cluster":{"dataplanes":["iptables"]}}]}`, "needs the top-level"},
		{"cluster without engine", `{"suites":[{` + ok + `,"cluster":{"dataplanes":["iptables"]}}]}`, "min_engine"},
		{"bad pins", `{"kind":{"kind":{"version":"latest"},"node_image":"kindest/node:v1","calico":{"images":{"c":"v1"}}},"suites":[{` + ok + `}]}`, "calico image c needs a digest"},
		{"pins without images", `{"kind":{},"suites":[{` + ok + `}]}`, "digests of its images"},
		{"no dataplane", `{"suites":[{` + ok + `,"cluster":{"dataplanes":[]}}]}`, "at least one dataplane"},
		{"unknown dataplane", `{"suites":[{` + ok + `,"cluster":{"dataplanes":["bpf"]}}]}`, "unknown dataplane"},
		{"dataplane twice", `{"suites":[{` + ok + `,"cluster":{"dataplanes":["ebpf","ebpf"]}}]}`, "listed twice"},
		{"cluster image tag", `{"suites":[{` + ok + `,"cluster":{"dataplanes":["ebpf"],"images":{"I":"alpine:3"}}}]}`, "not pinned by digest"},
		{"cluster image env", `{"suites":[{` + ok + `,"cluster":{"dataplanes":["ebpf"],"images":{"a=b":"alpine` + digest + `"}}}]}`, "not an environment variable"},
		{"cluster with images", `{"suites":[{` + ok + `,"images":{"I":"a` + digest + `"},"cluster":{"dataplanes":["ebpf"]}}]}`, "under cluster, not images"},
		{"cluster with containers", `{"suites":[{` + ok + `,"containers":{"I":"a` + digest + `"},"cluster":{"dataplanes":["ebpf"]}}]}`, "under cluster, not images"},
		{"long timeout", `{"suites":[{` + ok + `,"cluster":{"dataplanes":["ebpf"],"timeout":"19m"}}]}`, "cluster timeout"},
		{"bad timeout", `{"suites":[{` + ok + `,"cluster":{"dataplanes":["ebpf"],"timeout":"18"}}]}`, "cluster timeout"},
		{"reserved env", `{"suites":[{` + ok + `,"cluster":{"dataplanes":["ebpf"],"images":{"KIND_CLUSTER":"alpine` + digest + `"}}}]}`, "is set by gox"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := repotest.New(t)
			f.AddModule("ulid", repo.Foundation)
			f.Write(integration.ListFile, tt.list)
			m, err := repo.Load(f.Root)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := integration.Load(f.Root, m); !errors.Is(err, integration.ErrList) || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("Load = %v, want ErrList with %q", err, tt.want)
			}
		})
	}
}

func TestLoadExample(t *testing.T) {
	t.Parallel()
	f := repotest.New(t)
	f.AddModule("ulid", repo.Foundation)
	f.Write("examples/demo/go.mod", "module example.com/demo\n")
	list := `{"suites":[{"module":"examples/%s","suite":"a","run":"x","require":["x"]}]}`
	for name, want := range map[string]bool{"demo": true, "nope": false} {
		f.Write(integration.ListFile, fmt.Sprintf(list, name))
		m, err := repo.Load(f.Root)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := integration.Load(f.Root, m); (err == nil) != want {
			t.Errorf("Load with examples/%s: %v", name, err)
		}
	}
}

func TestSelect(t *testing.T) {
	t.Parallel()
	suites := []integration.Suite{{Module: "a"}, {Module: "b"}}
	tests := []struct {
		name    string
		modules []string
		files   []string
		want    int
	}{
		{"unrelated", []string{"c"}, []string{"c/x.go"}, 0},
		{"module", []string{"b"}, []string{"b/x.go"}, 1},
		{"list", nil, []string{integration.ListFile}, 3},
		{"workflow", nil, []string{integration.WorkflowFile}, 3},
		{"tooling", nil, []string{"scripts/internal/x.go"}, 1},
	}
	suites = append(suites, integration.Suite{Module: integration.ToolingModule})
	for _, tt := range tests {
		if got := integration.Select(suites, tt.modules, tt.files); len(got) != tt.want {
			t.Errorf("%s: %v, want %d suites", tt.name, got, tt.want)
		}
	}
}

// The tests below check this repository's own files.

func read(t *testing.T, name string) (root, content string) {
	t.Helper()
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	root, err = repo.FindRoot(wd)
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name)))
	if err != nil {
		t.Fatal(err)
	}
	return root, string(data)
}

// TestRepositoryList checks that the checked-in list is valid, so every image
// is pinned by digest, that the hostexec Docker tests are in it and that
// every required test exists.
func TestRepositoryList(t *testing.T) {
	t.Parallel()
	root, _ := read(t, integration.ListFile)
	m, err := repo.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	suites, err := integration.Load(root, m)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(suites, func(s integration.Suite) bool { return s.Module == "hostexec" && s.NeedsDocker() }) {
		t.Error("no hostexec Docker suite")
	}
	for _, s := range suites {
		var files []string
		err := filepath.WalkDir(filepath.Join(root, filepath.FromSlash(s.Module)), func(path string, d fs.DirEntry, err error) error {
			if err == nil && !d.IsDir() && strings.HasSuffix(path, "_test.go") {
				files = append(files, path)
			}
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		var src strings.Builder
		for _, name := range files {
			data, err := os.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			src.Write(data)
		}
		for _, name := range s.Require {
			top, _, _ := strings.Cut(name, "/")
			if !strings.Contains(src.String(), "func "+top+"(t *testing.T)") {
				t.Errorf("%s: required test %s does not exist", s.Module, top)
			}
		}
	}
}

// TestRepositoryWorkflow checks that the workflow gets no secret and that it
// stays outside the required check.
func TestRepositoryWorkflow(t *testing.T) {
	t.Parallel()
	_, workflow := read(t, integration.WorkflowFile)
	runners := regexp.MustCompile(`(?m)runs-on: (.*)$`).FindAllStringSubmatch(workflow, -1)
	if len(runners) == 0 || slices.ContainsFunc(runners, func(m []string) bool { return m[1] != "ubuntu-24.04" }) {
		t.Errorf("runs-on = %q, want only the hosted ubuntu-24.04", runners)
	}
	for _, forbidden := range []string{
		"self-hosted", "SELF_HOSTED",
		"secrets", "github.token", "GITHUB_TOKEN", "id-token", "environment:",
		"pull_request_target", "workflow_run", ": write",
	} {
		if strings.Contains(workflow, forbidden) {
			t.Errorf("workflow contains %q", forbidden)
		}
	}
	pinned := regexp.MustCompile(`^(\./.*|[^@]+@[0-9a-f]{40})$`)
	for _, m := range regexp.MustCompile(`(?m)uses: (\S+)`).FindAllStringSubmatch(workflow, -1) {
		if !pinned.MatchString(m[1]) {
			t.Errorf("action %s is not pinned to a commit", m[1])
		}
	}
	if _, ci := read(t, ".github/workflows/ci.yml"); strings.Contains(ci, "integration.yml") || strings.Contains(ci, "gox integration") {
		t.Error("ci.yml runs integration tests")
	}
}
