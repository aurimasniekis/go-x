//go:build integration

// The smoke suite of the kind cluster that "gox integration" creates (see the
// "kind" suite of scripts in .github/integration.json). It shows that the
// cluster works and that Calico enforces policies on both address families.
// Namespaces are not removed: the cluster is thrown away, and after a failure
// gox prints their events.
package integration_test

import (
	"archive/tar"
	"bytes"
	"context"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// getenv returns a variable that gox sets; without it nothing is verified.
func getenv(t *testing.T, name string) string {
	t.Helper()
	v := os.Getenv(name)
	if v == "" {
		t.Skipf("%s is not set: run this suite with make integration MODULE=scripts", name)
	}
	return v
}

func kubectl(ctx context.Context, stdin string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "kubectl", args...)
	cmd.Stdin = strings.NewReader(stdin)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func mustKubectl(t *testing.T, stdin string, args ...string) string {
	t.Helper()
	out, err := kubectl(t.Context(), stdin, args...)
	if err != nil {
		t.Fatalf("kubectl %s: %v\n%s", strings.Join(args, " "), err, out)
	}
	return out
}

func TestIntegrationKindReady(t *testing.T) {
	t.Parallel()
	getenv(t, "KIND_CLUSTER") // the KUBECONFIG below is the cluster's

	ready := mustKubectl(t, "", "get", "nodes", "-o",
		`jsonpath={range .items[*]}{.status.conditions[?(@.type=="Ready")].status} {end}`)
	if ready != "True True True" {
		t.Errorf("nodes ready = %q, want three", ready)
	}
	for _, cidr := range []string{"{.items[*].spec.podCIDRs[0]}", "{.items[*].spec.podCIDRs[1]}"} {
		if got := mustKubectl(t, "", "get", "nodes", "-o", "jsonpath="+cidr); len(strings.Fields(got)) != 3 {
			t.Errorf("pod CIDRs %s = %q, want one of each family on every node", cidr, got)
		}
	}
}

// docker runs a docker command and returns what it printed.
func docker(ctx context.Context, stdin io.Reader, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdin = stdin
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// TestIntegrationKindDataplane looks at what Calico loaded into the kernel of
// every node, not at what it was asked to do.
func TestIntegrationKindDataplane(t *testing.T) {
	t.Parallel()
	dataplane := getenv(t, "KIND_DATAPLANE")

	onNode := func(node, script string) string {
		t.Helper()
		out, err := docker(t.Context(), nil, "exec", node, "sh", "-c", script)
		if err != nil {
			t.Fatalf("%s: %s: %v\n%s", node, script, err, out)
		}
		return out
	}
	for node := range strings.FieldsSeq(mustKubectl(t, "", "get", "nodes", "-o", "jsonpath={.items[*].metadata.name}")) {
		chains := onNode(node, "iptables-save; ip6tables-save")
		tables := onNode(node, "nft list tables")
		maps := onNode(node, "ls /sys/fs/bpf/tc/globals 2>/dev/null || true")
		got := map[string]bool{
			"iptables chains": strings.Contains(chains, ":cali-"),
			"nftables tables": strings.Contains(tables, "table ip calico") && strings.Contains(tables, "table ip6 calico"),
			"BPF maps":        strings.Contains(maps, "cali_v4_ct") && strings.Contains(maps, "cali_v6_ct"),
		}
		t.Logf("%s: %v\ntables:\n%s\nmaps:\n%s", node, got, tables, maps)
		var want map[string]bool
		switch dataplane {
		case "iptables":
			want = map[string]bool{"iptables chains": true, "nftables tables": false, "BPF maps": false}
		case "nftables":
			want = map[string]bool{"nftables tables": true, "BPF maps": false}
		case "ebpf":
			want = map[string]bool{"nftables tables": false, "BPF maps": true}
		default:
			t.Fatalf("unknown dataplane %q", dataplane)
		}
		for what, present := range want {
			if got[what] != present {
				t.Errorf("%s on %s: %s present = %v, want %v", node, dataplane, what, got[what], present)
			}
		}
	}
	proxy := mustKubectl(t, "", "-n", "kube-system", "get", "daemonset", "-o", "name")
	if got := strings.Contains(proxy, "kube-proxy"); got == (dataplane == "ebpf") {
		t.Errorf("kube-proxy present = %v on %s", got, dataplane)
	}
}

// pod is an agnhost Pod running the given subcommand. extra is added to its
// spec, such as "nodeName: x".
func pod(namespace, name, image, args string, extra ...string) string {
	var spec strings.Builder
	for _, e := range extra {
		spec.WriteString("\n  " + e)
	}
	return `---
apiVersion: v1
kind: Pod
metadata: {name: ` + name + `, namespace: ` + namespace + `, labels: {app: ` + name + `}}
spec:
  terminationGracePeriodSeconds: 0` + spec.String() + `
  containers:
    - {name: main, image: "` + image + `", imagePullPolicy: Never, args: [` + args + `]}
`
}

// start creates a namespace with the Pods and waits for them.
func start(t *testing.T, namespace string, pods ...string) {
	t.Helper()
	mustKubectl(t, "", "create", "namespace", namespace)
	mustKubectl(t, strings.Join(pods, ""), "apply", "-f", "-")
	mustKubectl(t, "", "-n", namespace, "wait", "--for=condition=Ready", "--timeout=120s", "pod", "--all")
}

type target struct{ protocol, address string }

// blockedInARow is how many attempts must time out one after the other: a
// single timeout can be a lost packet or a busy machine.
const blockedInARow = 3

// eventually retries from a Pod until the connection works, or until it is
// blocked.
func eventually(t *testing.T, namespace, from string, to target, works bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	for blocked := 0; ; {
		out, err := kubectl(ctx, "", "-n", namespace, "exec", from, "--",
			"/agnhost", "connect", to.address, "--protocol="+to.protocol, "--timeout=2s")
		// agnhost says TIMEOUT when packets are dropped; any other failure
		// is not the policy's.
		if strings.Contains(out, "TIMEOUT") {
			blocked++
		} else {
			blocked = 0
		}
		if works && err == nil || !works && blocked == blockedInARow {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("from %s to %s %s: works = %v not reached: %v %s", from, to.protocol, to.address, works, err, out)
		case <-time.After(time.Second):
		}
	}
}

// byFamily sorts addresses into "IPv4" and "IPv6" and wants one of each.
func byFamily(t *testing.T, addresses string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for ip := range strings.FieldsSeq(addresses) {
		family := "IPv4"
		if strings.Contains(ip, ":") {
			family = "IPv6"
		}
		out[family] = ip
	}
	if len(out) != 2 {
		t.Fatalf("want an IPv4 and an IPv6 address, got %q", addresses)
	}
	return out
}

// TestIntegrationKindDefaultDeny shows that a default deny blocks connections
// that work without it, to a Pod and to the canary outside the cluster.
func TestIntegrationKindDefaultDeny(t *testing.T) {
	t.Parallel()
	const ns = "kind-deny"
	image := getenv(t, "SMOKE_IMAGE")
	canary := map[string]string{"IPv4": getenv(t, "KIND_CANARY_IPV4"), "IPv6": getenv(t, "KIND_CANARY_IPV6")}
	tcp, udp := getenv(t, "KIND_CANARY_TCP_PORT"), getenv(t, "KIND_CANARY_UDP_PORT")

	// "client" gets the deny, "control" never does.
	start(t, ns, pod(ns, "server", image, "netexec, --http-port=8080"),
		pod(ns, "client", image, "pause"), pod(ns, "control", image, "pause"))
	server := byFamily(t, mustKubectl(t, "", "-n", ns, "get", "pod", "server", "-o", "jsonpath={.status.podIPs[*].ip}"))
	targets := map[string][]target{}
	for _, family := range []string{"IPv4", "IPv6"} {
		targets[family] = []target{
			{"tcp", net.JoinHostPort(server[family], "8080")},
			{"tcp", net.JoinHostPort(canary[family], tcp)},
			{"udp", net.JoinHostPort(canary[family], udp)},
		}
		for _, to := range targets[family] {
			eventually(t, ns, "client", to, true)
		}
	}

	mustKubectl(t, `apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: default-deny, namespace: `+ns+`}
spec:
  podSelector: {matchLabels: {app: client}}
  policyTypes: [Egress]
`, "apply", "-f", "-")

	for _, family := range []string{"IPv4", "IPv6"} {
		t.Run(family, func(t *testing.T) {
			t.Parallel()
			for _, to := range targets[family] {
				eventually(t, ns, "client", to, false)
				eventually(t, ns, "control", to, true)
			}
		})
	}
}

// TestIntegrationKindOwnNode shows defaultEndpointToHostAction Drop at work: a
// Pod without any policy cannot reach a port of its own node. The same port
// answers the node's own network and a Pod of another node.
func TestIntegrationKindOwnNode(t *testing.T) {
	t.Parallel()
	const ns = "kind-node"
	image := getenv(t, "SMOKE_IMAGE")
	cluster := getenv(t, "KIND_CLUSTER")
	node, other := cluster+"-worker", cluster+"-worker2"
	on := func(n string) string { return "nodeName: " + n }

	start(t, ns,
		pod(ns, "server", image, "netexec, --http-port=8090, --udp-port=8091", on(node), "hostNetwork: true"),
		pod(ns, "control", image, "pause", on(node), "hostNetwork: true"),
		pod(ns, "client", image, "pause", on(node)),
		pod(ns, "remote", image, "pause", on(other)))
	addresses := byFamily(t, mustKubectl(t, "", "get", "node", node, "-o",
		`jsonpath={.status.addresses[?(@.type=="InternalIP")].address}`))
	for _, family := range []string{"IPv4", "IPv6"} {
		t.Run(family, func(t *testing.T) {
			t.Parallel()
			to := target{"tcp", net.JoinHostPort(addresses[family], "8090")}
			eventually(t, ns, "control", to, true)
			eventually(t, ns, "remote", to, true)
			eventually(t, ns, "client", to, false)
		})
	}
}

// TestIntegrationKindLoad builds an image, loads it into the nodes with kind
// and runs it: the way for a suite to test what it builds. The image is tagged
// with the cluster's name, so gox removes it should the test not get to.
func TestIntegrationKindLoad(t *testing.T) {
	t.Parallel()
	const ns = "kind-load"
	kind, cluster := getenv(t, "KIND"), getenv(t, "KIND_CLUSTER")
	ref := "gox.local/kind-smoke:" + cluster
	dir := t.TempDir()
	source := filepath.Join(dir, "main.go")
	err := os.WriteFile(source,
		[]byte("package main\n\nimport \"time\"\n\nfunc main() {\n\tfor {\n\t\ttime.Sleep(time.Hour)\n\t}\n}\n"), 0o600)
	if err != nil {
		t.Fatal(err)
	}
	binary := filepath.Join(dir, "sleeper")
	build := exec.CommandContext(t.Context(), "go", "build", "-o", binary, source)
	build.Env = append(os.Environ(), "CGO_ENABLED=0", "GOWORK=off")
	if out, err := build.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v\n%s", err, out)
	}

	// An image of one file, imported rather than built: no build cache.
	content, err := os.ReadFile(binary)
	if err != nil {
		t.Fatal(err)
	}
	var archive bytes.Buffer
	w := tar.NewWriter(&archive)
	if err := w.WriteHeader(&tar.Header{Name: "sleeper", Mode: 0o755, Size: int64(len(content))}); err != nil {
		t.Fatal(err)
	}
	if _, err := w.Write(content); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if out, err := docker(context.WithoutCancel(t.Context()), nil, "image", "rm", ref); err != nil {
			t.Errorf("remove %s: %v\n%s", ref, err, out)
		}
	})
	if out, err := docker(t.Context(), &archive, "import", "--change", `ENTRYPOINT ["/sleeper"]`, "-", ref); err != nil {
		t.Fatalf("docker import: %v\n%s", err, out)
	}
	load := exec.CommandContext(t.Context(), kind, "load", "docker-image", ref, "--name", cluster)
	if out, err := load.CombinedOutput(); err != nil {
		t.Fatalf("kind load: %v\n%s", err, out)
	}
	start(t, ns, `apiVersion: v1
kind: Pod
metadata: {name: built, namespace: `+ns+`}
spec:
  terminationGracePeriodSeconds: 0
  containers:
    - {name: main, image: "`+ref+`", imagePullPolicy: Never}
`)
}
