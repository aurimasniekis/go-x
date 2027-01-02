package integration_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"maps"
	"os"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/aurimasniekis/go-x/scripts/internal/integration"
)

const releasedManifest = `data:
  cni: |
              "type": "calico-ipam"
spec:
          - image: quay.io/calico/node:v1.0.0
            - name: FELIX_DEFAULTENDPOINTTOHOSTACTION
              value: "ACCEPT"
            - name: FELIX_IPV6SUPPORT
              value: "false"
`

const nodeImage = "kindest/node:v1" + digest

// host is a fake of a machine with docker, kind and kubectl. It keeps the
// objects of the engine, so that a leftover is what the run failed to remove.
type host struct {
	fail     string // a command containing this fails
	skip     bool
	failing  bool   // a test fails
	leak     string // an image the tests leave behind
	rootless bool
	manifest string // released calico.yaml; releasedManifest when empty
	// during runs while the tests run.
	during func()
	hang   string // a command containing this returns only when canceled
	// cut cancels the run at a command containing it; what that command
	// creates appears two seconds later.
	cut      string
	cancel   context.CancelFunc
	late     func()
	lateFrom time.Time

	objects map[string][]string // by kind: container, network, volume, image
	calls   []string
	env     []string // of go test
	applied string   // the calico.yaml that was applied
}

func (h *host) add(kind, id string) { h.objects[kind] = append(h.objects[kind], id) }

func (h *host) drop(kind, prefix string) {
	h.objects[kind] = slices.DeleteFunc(h.objects[kind], func(id string) bool { return strings.HasPrefix(id, prefix) })
}

func (h *host) exec(ctx context.Context, c integration.Command) error {
	if h.late != nil && !time.Now().Before(h.lateFrom) {
		h.late()
		h.late = nil
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	args := slices.Clone(c.Args)
	args[0] = args[0][strings.LastIndex(args[0], "/")+1:] // kind is run by path
	line := strings.Join(args, " ")
	h.calls = append(h.calls, line)
	has := func(prefix string) bool { return strings.HasPrefix(line, prefix) }
	if h.fail != "" && strings.Contains(line, h.fail) && !has("docker ps --all --quiet --no-trunc --filter") {
		_, _ = io.WriteString(c.Stderr, "boom\n")
		return errors.New("exit status 1")
	}
	if h.hang != "" && strings.Contains(line, h.hang) {
		<-ctx.Done()
		return ctx.Err()
	}
	if h.cut != "" && strings.Contains(line, h.cut) {
		name := args[4]
		h.late = func() {
			if args[0] == "kind" {
				h.add("network", name)
				name += "-control-plane"
			}
			h.add("container", name)
		}
		h.lateFrom = time.Now().Add(2 * time.Second)
		h.cancel()
		return ctx.Err()
	}
	say := func(s ...string) { _, _ = io.WriteString(c.Stdout, strings.Join(s, "\n")+"\n") }
	last := args[len(args)-1]
	switch {
	case has("docker version"):
		say("28.0.4")
	case has("docker info"):
		if h.rootless {
			say(`{"SecurityOptions":["name=rootless"],"CgroupVersion":"2","MemoryLimit":false}`)
		} else {
			say(`{"SecurityOptions":["name=seccomp"],"CgroupVersion":"2"}`)
		}
	case has("docker image ls") && strings.Contains(line, "--digests"):
		for _, ref := range h.objects["image"] {
			name, digest, pinned := strings.Cut(ref, "@")
			repository, tag, tagged := strings.Cut(name, ":")
			if pinned {
				tag = "<none>" // pulled by digest
			} else {
				digest = "<none>"
				if !tagged {
					tag = "latest"
				}
			}
			say(repository + " " + tag + " " + digest)
		}
	case has("docker image ls"):
		say(h.objects["image"]...)
	case has("docker ps") && strings.Contains(line, "--filter"):
		prefix := strings.TrimPrefix(last, "name=^")
		say(slices.DeleteFunc(slices.Clone(h.objects["container"]), func(n string) bool { return !strings.HasPrefix(n, prefix) })...)
	case has("docker ps"):
		say(h.objects["container"]...)
	case has("docker volume ls"):
		say(h.objects["volume"]...)
	case has("docker network ls") && strings.Contains(line, "--filter"):
		say(slices.DeleteFunc(slices.Clone(h.objects["network"]), func(n string) bool { return last != "name=^"+n+"$" })...)
	case has("docker network ls"):
		say(h.objects["network"]...)
	case has("docker pull"):
		if !slices.Contains(h.objects["image"], repoDigest(last)) {
			h.add("image", repoDigest(last))
		}
	case has("docker image rm"):
		h.objects["image"] = slices.DeleteFunc(h.objects["image"], func(ref string) bool {
			name, _, _ := strings.Cut(ref, "@")
			return ref == repoDigest(last) || name == last
		})
	case has("docker run"):
		h.add("container", args[4])
	case has("docker rm"):
		for _, id := range args[4:] {
			h.objects["container"] = slices.DeleteFunc(h.objects["container"], func(c string) bool { return c == id })
			h.drop("volume", strings.TrimSuffix(id, "control-plane")) // its anonymous volume
		}
	case has("docker network rm"):
		h.drop("network", last)
	case has("docker inspect"):
		say("172.18.0.5 fc00::5")
	case has("kind create"):
		name := args[4]
		h.add("container", name+"-control-plane")
		h.add("volume", name+"-var")
		h.add("network", name)
	case has("kind delete"):
		name := args[4]
		h.drop("container", name+"-")
		h.drop("volume", name+"-")
	case has("kind get nodes"):
		say("node-a", "node-b")
	case has("kubectl"):
		switch {
		case strings.Contains(line, "apply -f"):
			data, err := os.ReadFile(last)
			if err != nil {
				return err
			}
			h.applied = string(data)
		case strings.Contains(line, "get namespaces"):
			if h.env == nil {
				say("default kube-system")
			} else {
				say("default kube-system smoke")
			}
		case strings.Contains(line, "get pods -l"):
			say("calico-node-x")
		}
	case has("go test"):
		h.env = c.Env
		if h.during != nil {
			h.during()
			if err := ctx.Err(); err != nil {
				return err
			}
		}
		if h.leak != "" {
			h.add("image", h.leak)
		}
		action := "pass"
		switch {
		case h.skip:
			action = "skip"
		case h.failing:
			action = "fail"
		}
		_, _ = io.WriteString(c.Stdout, stream("run TestIntegration", action+" TestIntegration", action+" -"))
	}
	return nil
}

// repoDigest is how the engine records a pulled reference: without its tag.
func repoDigest(ref string) string {
	name, digest, pinned := strings.Cut(ref, "@")
	if !pinned {
		return ref
	}
	repository, _, _ := strings.Cut(name, ":")
	return repository + "@" + digest
}

func sum(s string) string {
	h := sha256.Sum256([]byte(s))
	return hex.EncodeToString(h[:])
}

func clusterSuite(manifest string) integration.Suite {
	pins := &integration.Pins{NodeImage: nodeImage, CanaryImage: "agnhost" + digest}
	pins.Kind = integration.Download{Version: "v0.1.0", SHA256: sum("kind binary")}
	pins.Calico.Download = integration.Download{Version: "v1.0.0", SHA256: sum(manifest)}
	pins.Calico.Images = map[string]string{"quay.io/calico/node": strings.TrimPrefix(digest, "@")}
	return integration.Suite{
		Module: integration.ToolingModule, Name: "kind", Run: "^TestIntegration", MinEngine: "28.0",
		Require: []string{"TestIntegration"}, Pins: pins,
		Cluster: &integration.Cluster{
			Dataplanes: []string{integration.IPTables, integration.NFTables, integration.EBPF},
			Images:     map[string]string{"SMOKE": "smoke" + digest},
		},
	}
}

// runCluster runs the cluster suite on h and returns the verdict and output.
func runCluster(ctx context.Context, t *testing.T, h *host, dataplane string) (integration.Report, string) {
	t.Helper()
	if h.objects == nil {
		h.objects = map[string][]string{"container": {"other"}, "network": {"bridge", "kind"}, "volume": nil, "image": {"old"}}
	}
	manifest := h.manifest
	if manifest == "" {
		manifest = releasedManifest
	}
	var out strings.Builder
	report := integration.Runner{
		Root: t.TempDir(), Out: &out, Exec: h.exec, Dataplane: dataplane, Platform: "linux/amd64",
		Fetch: func(_ context.Context, url string) ([]byte, error) {
			if strings.HasSuffix(url, "calico.yaml") {
				return []byte(manifest), nil
			}
			return []byte("kind binary"), nil
		},
	}.Run(ctx, clusterSuite(releasedManifest))
	return report, out.String()
}

func (h *host) ran(part string) bool {
	return h.index(part) >= 0
}

// index is the position of the first call containing part, or -1.
func (h *host) index(part string) int {
	return slices.IndexFunc(h.calls, func(c string) bool { return strings.Contains(c, part) })
}

// clean fails unless the engine has exactly the objects from before the run.
func (h *host) clean(t *testing.T) {
	t.Helper()
	want := map[string][]string{"container": {"other"}, "network": {"bridge", "kind"}, "volume": {}, "image": {"old"}}
	if !maps.EqualFunc(h.objects, want, slices.Equal[[]string]) {
		t.Errorf("engine after the run = %v, want %v", h.objects, want)
	}
}

func TestRunCluster(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		host      host
		dataplane string
		ok        bool
		want      string // in the report
		diagnosed bool
		dirty     bool // something is meant to be left
	}{
		{name: "pass", ok: true, want: "Dataplane iptables"},
		{name: "nftables", dataplane: "nftables", ok: true, want: "Dataplane nftables"},
		{name: "ebpf", dataplane: "ebpf", ok: true, want: "Dataplane ebpf"},
		{name: "unknown dataplane", dataplane: "x", want: "no dataplane"},
		{name: "failing test", host: host{failing: true}, want: "failed", diagnosed: true},
		{name: "skipped test", host: host{skip: true}, want: "not verified", diagnosed: true},
		{name: "rootless", host: host{rootless: true}, want: "Delegate=yes"},
		{name: "no docker info", host: host{fail: "docker info"}, want: "docker info"},
		{name: "no kubectl", host: host{fail: "kubectl version"}, want: "needs kubectl"},
		{name: "no image list", host: host{fail: "docker image ls"}, want: "list Docker objects"},
		{name: "pull", host: host{fail: "docker pull"}, want: "pull kindest/node"},
		{name: "checksum", host: host{manifest: "changed"}, want: "checksum mismatch"},
		{name: "create", host: host{fail: "kind create"}, want: "set up the cluster"},
		{name: "calico", host: host{fail: "daemonset/calico-node"}, want: "set up the cluster", diagnosed: true},
		{name: "canary", host: host{fail: "docker run"}, want: "start the canary", diagnosed: true},
		{name: "canary address", host: host{fail: "docker inspect"}, want: "inspect the canary", diagnosed: true},
		{name: "load", host: host{fail: "crictl pull"}, want: "on node-a", diagnosed: true},
		{name: "delete", host: host{fail: "kind delete"}, want: "delete the cluster"},
		{name: "remove network", host: host{fail: "network rm"}, want: "network left behind: gox-it-", dirty: true},
		{name: "remove image", host: host{fail: "image rm"}, want: "image left behind: kindest/node@sha256:", dirty: true},
		{name: "image of the tests", host: host{leak: "built"}, want: "image left behind: built", diagnosed: true, dirty: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			h := tt.host
			report, out := runCluster(t.Context(), t, &h, tt.dataplane)
			md := report.Markdown("t")
			if report.OK() != tt.ok || !strings.Contains(md, tt.want) {
				t.Errorf("OK = %v, want %v with %q:\n%s", report.OK(), tt.ok, tt.want, md)
			}
			// A leftover found only after cleanup does not print the logs.
			if tt.name != "image of the tests" {
				if got := strings.Contains(out, "--- logs of calico-node-x"); got != tt.diagnosed {
					t.Errorf("diagnostics printed = %v, want %v:\n%s", got, tt.diagnosed, out)
				}
			}
			if !tt.dirty {
				h.clean(t)
			}
		})
	}
}

func TestRunClusterEnvironment(t *testing.T) {
	t.Parallel()
	var h host
	report, _ := runCluster(t.Context(), t, &h, "ebpf")
	if !report.OK() {
		t.Fatal(report.Markdown("t"))
	}
	env := map[string]string{}
	for _, kv := range h.env {
		k, v, _ := strings.Cut(kv, "=")
		env[k] = v
	}
	for k, want := range map[string]string{
		"KIND_DATAPLANE": "ebpf", "KIND_CANARY_IPV4": "172.18.0.5", "KIND_CANARY_IPV6": "fc00::5",
		"KIND_CANARY_TCP_PORT": "8080", "KIND_CANARY_UDP_PORT": "8081", "SMOKE": "smoke" + digest, "GOWORK": "off",
	} {
		if env[k] != want {
			t.Errorf("%s = %q, want %q", k, env[k], want)
		}
	}
	if !strings.HasPrefix(env["KIND_CLUSTER"], "gox-it-") || env["KUBECONFIG"] == "" || env["KIND"] == "" {
		t.Errorf("test environment = %v", env)
	}
	if _, err := os.Stat(env["KUBECONFIG"]); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("temporary directory still there: %v", err)
	}
	for _, want := range []string{
		"image: quay.io/calico/node" + digest, `value: "DROP"`, "FELIX_BPFENABLED", "CALICO_IPV6POOL_CIDR", "assign_ipv6",
	} {
		if !strings.Contains(h.applied, want) {
			t.Errorf("applied manifest lacks %q:\n%s", want, h.applied)
		}
	}
	if !h.ran("create configmap") || !h.ran("-timeout=15m") {
		t.Errorf("calls = %q", h.calls)
	}
}

// TestRunClusterWorkersFirst checks, for every dataplane, that coredns and
// calico-kube-controllers move to the workers after the nodes are ready and
// before their rollouts are waited for.
func TestRunClusterWorkersFirst(t *testing.T) {
	t.Parallel()
	for _, dataplane := range []string{integration.IPTables, integration.NFTables, integration.EBPF} {
		t.Run(dataplane, func(t *testing.T) {
			t.Parallel()
			var h host
			report, _ := runCluster(t.Context(), t, &h, dataplane)
			if !report.OK() {
				t.Fatal(report.Markdown("t"))
			}
			ready := h.index("wait --for=condition=Ready nodes")
			if ready < 0 {
				t.Fatalf("nodes are not waited for: %q", h.calls)
			}
			for _, name := range []string{"coredns", "calico-kube-controllers"} {
				patch := h.index("patch deployment " + name + " --type=merge")
				rollout := h.index("rollout status deployment/" + name)
				if patch < 0 || rollout < 0 || patch < ready || patch > rollout {
					t.Errorf("%s: nodes ready at %d, patch at %d, rollout at %d: %q", name, ready, patch, rollout, h.calls)
				}
			}
		})
	}
}

// TestRunClusterDiagnostics checks that a failure prints the events of the
// namespaces the tests created, not of the cluster's own.
func TestRunClusterDiagnostics(t *testing.T) {
	t.Parallel()
	h := host{failing: true}
	_, out := runCluster(t.Context(), t, &h, "")
	if !strings.Contains(out, "--- events in smoke") || !strings.Contains(out, "--- events in default") ||
		strings.Contains(out, "--- events in kube-system") {
		t.Errorf("output:\n%s", out)
	}
}

// TestRunClusterInterrupted cancels the run while the tests run, and while a
// command creates something that the engine finishes after the client is gone.
func TestRunClusterInterrupted(t *testing.T) {
	t.Parallel()
	for name, cut := range map[string]string{"tests": "", "create": "kind create", "canary": "docker run"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				h := host{cut: cut, cancel: cancel}
				if cut == "" {
					h.during = cancel
				}
				report, _ := runCluster(ctx, t, &h, "")
				if report.OK() {
					t.Error("an interrupted run is verified")
				}
				if h.late != nil {
					t.Error("cleanup ended before the late object appeared")
				}
				h.clean(t)
			})
		})
	}
}

// TestRunClusterHangingDiagnostics checks that collecting logs cannot use up
// the time of the cleanup.
func TestRunClusterHangingDiagnostics(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		h := host{failing: true, hang: " logs calico-node"}
		report, _ := runCluster(t.Context(), t, &h, "")
		if report.OK() || !h.ran("kind delete cluster") || !h.ran("--request-timeout=") {
			t.Errorf("calls = %q\n%s", h.calls, report.Markdown("t"))
		}
		h.clean(t)
	})
}

// TestRunClusterImagesThatWereThere checks that cleanup removes only what the
// run pulled, also when the engine fails or the run is cut short.
func TestRunClusterImagesThatWereThere(t *testing.T) {
	t.Parallel()
	there := "kindest/node" + digest // as the engine lists it
	for name, h := range map[string]host{
		"pass":       {},
		"pull fails": {fail: "docker pull"},
		"list fails": {fail: "image ls --all --digests"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h.objects = map[string][]string{"image": {there}}
			report, _ := runCluster(t.Context(), t, &h, "")
			if !slices.Equal(h.objects["image"], []string{there}) || h.ran("image rm kindest") {
				t.Errorf("images = %q, calls = %q\n%s", h.objects["image"], h.calls, report.Markdown("t"))
			}
		})
	}
}

func TestRunClusterBadManifest(t *testing.T) {
	t.Parallel()
	for name, change := range map[string][2]string{
		"no action":     {`"ACCEPT"`, `"RETURN"`},
		"unpinned":      {"calico/node:v1.0.0", "calico/other:v1.0.0"},
		"missing image": {"image: quay.io/calico/node:v1.0.0", ""},
		"comment":       {"node:v1.0.0", "node:v1.0.0 # x"},
		"flow style":    {"image: quay.io/calico/node:v1.0.0", "- {name: a, image: quay.io/calico/node:v1.0.0}"},
	} {
		manifest := strings.Replace(releasedManifest, change[0], change[1], 1)
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := host{manifest: manifest}
			h.objects = map[string][]string{}
			report := integration.Runner{
				Root: t.TempDir(), Out: io.Discard, Exec: h.exec, Platform: "linux/amd64",
				Fetch: func(_ context.Context, url string) ([]byte, error) {
					if strings.HasSuffix(url, "calico.yaml") {
						return []byte(manifest), nil
					}
					return []byte("kind binary"), nil
				},
			}.Run(t.Context(), clusterSuite(manifest))
			if md := report.Markdown("t"); report.OK() || !strings.Contains(md, "unexpected calico.yaml") {
				t.Error(md)
			}
			if h.ran("kind create") {
				t.Error("a cluster was created")
			}
		})
	}
}

func TestRunClusterElsewhere(t *testing.T) {
	t.Parallel()
	h := host{objects: map[string][]string{}}
	runner := integration.Runner{Root: t.TempDir(), Out: io.Discard, Exec: h.exec, Platform: "darwin/arm64"}
	md := runner.Run(t.Context(), clusterSuite("")).Markdown("t")
	if want := "linux/amd64, not " + runner.Platform; !strings.Contains(md, want) {
		t.Errorf("report lacks %q:\n%s", want, md)
	}
}
