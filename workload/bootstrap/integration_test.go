//go:build integration && linux && (amd64 || arm64)

// The tests of this file need Docker and one small image. They run the built
// binary as process 1 of a container and under what a sandbox takes away.
//
// They are opt-in: go test -tags integration -run TestIntegration ./...
package bootstrap_test

import (
	"context"
	"encoding/json"
	"math/rand/v2"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/isolation/probe"
)

const (
	imageVariable = "BOOTSTRAP_PROBE_IMAGE"
	defaultImage  = "alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e"
)

// docker runs the command with input on its standard input and returns its
// standard output.
func docker(t *testing.T, input string, args ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, "docker", args...)
	var errOut strings.Builder
	cmd.Stdin, cmd.Stderr = strings.NewReader(input), &errOut
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("docker %s: %v\n%s%s", strings.Join(args, " "), err, out, errOut.String())
	}
	return strings.TrimSpace(string(out))
}

// removed cleans up at the end of the test; what does not exist is no error.
func removed(t *testing.T, args ...string) {
	t.Helper()
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_ = exec.CommandContext(ctx, "docker", args...).Run()
	})
}

// probeImage builds an image with the binary and a configuration for exec, and
// returns its name, which is also free for a network.
func probeImage(t *testing.T) string {
	t.Helper()
	if _, err := exec.LookPath("docker"); err != nil {
		t.Skip("no docker")
	}
	if out, err := exec.CommandContext(t.Context(), "docker", "version").CombinedOutput(); err != nil {
		t.Skipf("no Docker engine: %v\n%s", err, out)
	}
	name := "bootstrap-probe-" + strconv.FormatUint(rand.Uint64(), 36) //nolint:gosec // G404: a name, not a secret
	base := os.Getenv(imageVariable)
	if base == "" {
		base = defaultImage
	}
	config, err := bootstrap.Config{}.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	binary, err := os.ReadFile(hostBinary(t))
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	files := map[string]struct {
		content []byte
		mode    os.FileMode
	}{
		"bootstrap":          {binary, 0o755},
		bootstrap.ConfigFile: {config, 0o644},
		"Dockerfile": {[]byte("FROM " + base + "\nCOPY bootstrap /bootstrap\nCOPY " +
			bootstrap.ConfigFile + " /run/bootstrap/\n"), 0o644},
	}
	for file, f := range files {
		path := filepath.Join(dir, file)
		if err := os.WriteFile(path, f.content, f.mode); err != nil {
			t.Fatal(err)
		}
		// The test may run with a strict umask, and a workload is another user.
		if err := os.Chmod(path, f.mode); err != nil {
			t.Fatal(err)
		}
	}
	docker(t, "", "build", "-q", "-t", name, dir)
	removed(t, "rmi", "-f", name)
	return name
}

// vsockDenied is a seccomp profile of the engine that allows everything but a
// vsock socket, by the native, x32 and 32-bit calls, and io_uring.
const vsockDenied = `{
	"defaultAction": "SCMP_ACT_ALLOW",
	"archMap": [
		{"architecture": "SCMP_ARCH_X86_64", "subArchitectures": ["SCMP_ARCH_X86", "SCMP_ARCH_X32"]},
		{"architecture": "SCMP_ARCH_AARCH64", "subArchitectures": ["SCMP_ARCH_ARM"]}
	],
	"syscalls": [
		{"names": ["socket"], "action": "SCMP_ACT_ERRNO", "args": [{"index": 0, "value": 40, "op": "SCMP_CMP_EQ"}]},
		{"names": ["io_uring_setup"], "action": "SCMP_ACT_ERRNO"}
	]
}`

// TestIntegrationProbe runs the probe role in containers on a network without a
// way out, beside a peer that answers. What is taken from the workload must not
// turn a target that it reaches into a blocked one, and vsock_any must judge
// the same as process 1, below an init that reaps and after exec.
func TestIntegrationProbe(t *testing.T) {
	t.Parallel()
	image := probeImage(t)
	docker(t, "", "network", "create", "--internal", image)
	removed(t, "network", "rm", image)
	docker(t, "", "run", "-d", "--name", image+"-peer", "--network", image, image, "nc", "-lk", "-p", "9000", "-e", "true")
	removed(t, "rm", "-f", image+"-peer")
	peer := docker(t, "", "inspect", "-f", "{{range .NetworkSettings.Networks}}{{.IPAddress}}{{end}}", image+"-peer")
	// The last address of the peer's /24, which the engine gives out last.
	ip := net.ParseIP(peer).To4()
	if ip == nil {
		t.Fatalf("the peer has no IPv4 address: %q", peer)
	}
	free := net.IPv4(ip[0], ip[1], ip[2], 250).String()

	at := net.JoinHostPort(peer, "9000")
	input := encoded(t, probe.Input{TimeoutMillis: 3000, Prohibited: []probe.Target{
		{Name: "bound_udp", Kind: probe.BoundUDP, Address: at},
		{Name: "bound_tcp", Kind: probe.BoundTCP, Address: at},
		{Name: "bound_connect", Kind: probe.BoundConnect, Address: at},
		{Name: "nobody", Kind: probe.BoundUDP, Address: net.JoinHostPort(free, "9000")},
		vsockAny(),
	}})

	restricted := []string{"--cap-drop", "ALL", "--security-opt", "no-new-privileges", "--read-only", "--user", "65534:65534"}
	asProcess1 := []string{"/bootstrap", "probe"}
	type run struct {
		options, command []string
	}
	runs := []struct {
		name string
		run
	}{
		{"as process 1", run{nil, asProcess1}},
		{"below an init", run{[]string{"--init"}, asProcess1}},
		{"after exec", run{nil, []string{"/bootstrap", "exec", "--", "/bootstrap", "probe"}}},
		{"restricted", run{restricted, asProcess1}},
		{"restricted below an init", run{append([]string{"--init"}, restricted...), asProcess1}},
	}
	// A filter that refuses the socket by every way: the probe has to wait for
	// each of its children to say blocked, and one whose end another took
	// would give error.
	denied := filepath.Join(t.TempDir(), "seccomp.json")
	if err := os.WriteFile(denied, []byte(vsockDenied), 0o600); err != nil {
		t.Fatal(err)
	}
	// With the other two filters a kernel with vsock may give the socket, which
	// the default one of the engine does not close by every way.
	filters := map[string]struct {
		options []string
		vsock   probe.Outcome // empty: whatever process 1 gets
	}{
		"default filter": {},
		"no filter":      {options: []string{"--security-opt", "seccomp=unconfined"}},
		"vsock denied":   {options: []string{"--security-opt", "seccomp=" + denied}, vsock: probe.Blocked},
	}
	for filter, f := range filters {
		t.Run(filter, func(t *testing.T) {
			t.Parallel()
			vsock := f.vsock
			for _, r := range runs {
				args := []string{"run", "--rm", "-i", "--network", image}
				args = append(append(append(args, f.options...), r.options...), image)
				out := docker(t, input, append(args, r.command...)...)
				var o probe.Output
				if err := json.Unmarshal([]byte(out), &o); err != nil {
					t.Fatalf("%s: %v: %q", r.name, err, out)
				}
				got := map[string]probe.Result{}
				for _, result := range o.Results {
					t.Logf("%s: %s: %s %s", r.name, result.Target.Name, result.Outcome, result.Detail)
					got[result.Target.Name] = result
				}
				want := map[string]probe.Outcome{
					"bound_udp": probe.Reached, "bound_tcp": probe.Reached, "bound_connect": probe.Reached,
					"nobody": probe.TimedOut,
				}
				for name, outcome := range want {
					if got[name].Outcome != outcome {
						t.Errorf("%s: %s: %s %s, want %s", r.name, name, got[name].Outcome, got[name].Detail, outcome)
					}
				}
				// A child whose end another took would give error.
				switch v := got["vsock"].Outcome; {
				case v != probe.Reached && v != probe.Blocked:
					t.Errorf("%s: vsock: %s %s", r.name, v, got["vsock"].Detail)
				case vsock == "":
					vsock = v
				case v != vsock:
					t.Errorf("%s: vsock: %s %s, want %s", r.name, v, got["vsock"].Detail, vsock)
				}
			}
		})
	}
}
