//go:build integration

// The smoke suite of the kind cluster that "gox integration" creates (see the
// "kind" suite of scripts in .github/integration.json). It shows that the
// cluster works and that Calico enforces policies on both address families.
// Namespaces are not removed: the cluster is thrown away, and after a failure
// gox prints their events.
package integration_test

import (
	"context"
	"net"
	"os"
	"os/exec"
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
	dataplane := getenv(t, "KIND_DATAPLANE")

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
	env := mustKubectl(t, "", "-n", "kube-system", "get", "daemonset", "calico-node", "-o",
		`jsonpath={range .spec.template.spec.containers[0].env[*]}{.name}={.value}{"\n"}{end}`)
	want := []string{"FELIX_DEFAULTENDPOINTTOHOSTACTION=DROP"}
	switch dataplane {
	case "nftables":
		want = append(want, "FELIX_NFTABLESMODE=Enabled")
	case "ebpf":
		want = append(want, "FELIX_BPFENABLED=true")
	}
	for _, w := range want {
		if !strings.Contains(env+"\n", w+"\n") {
			t.Errorf("calico-node lacks %s", w)
		}
	}
	proxy := mustKubectl(t, "", "-n", "kube-system", "get", "daemonset", "-o", "name")
	if got := strings.Contains(proxy, "kube-proxy"); got == (dataplane == "ebpf") {
		t.Errorf("kube-proxy present = %v on %s", got, dataplane)
	}
}

const smokeNamespace = "kind-smoke"

// pod is an agnhost Pod running the given subcommand.
func pod(name, image, args string) string {
	return `---
apiVersion: v1
kind: Pod
metadata: {name: ` + name + `, namespace: ` + smokeNamespace + `, labels: {app: ` + name + `}}
spec:
  terminationGracePeriodSeconds: 0
  containers:
    - {name: main, image: "` + image + `", imagePullPolicy: Never, args: [` + args + `]}
`
}

// connect opens a TCP connection from a Pod.
func connect(ctx context.Context, from, address string) (string, error) {
	return kubectl(ctx, "", "-n", smokeNamespace, "exec", from, "--", "/agnhost", "connect", address, "--timeout=2s")
}

// eventually retries until the connection works, or until it is blocked.
func eventually(t *testing.T, from, address string, works bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	for {
		out, err := connect(ctx, from, address)
		// agnhost says TIMEOUT when packets are dropped; any other failure
		// is not the policy's.
		if works && err == nil || !works && strings.Contains(out, "TIMEOUT") {
			return
		}
		select {
		case <-ctx.Done():
			t.Fatalf("from %s to %s: works = %v not reached: %v %s", from, address, works, err, out)
		case <-time.After(time.Second):
		}
	}
}

// TestIntegrationKindDefaultDeny shows that a default deny blocks connections
// that work without it, to a Pod and to the canary outside the cluster.
func TestIntegrationKindDefaultDeny(t *testing.T) {
	t.Parallel()
	image := getenv(t, "SMOKE_IMAGE")
	canary := map[string]string{"IPv4": getenv(t, "KIND_CANARY_IPV4"), "IPv6": getenv(t, "KIND_CANARY_IPV6")}
	port := getenv(t, "KIND_CANARY_TCP_PORT")

	mustKubectl(t, "", "create", "namespace", smokeNamespace)
	// "client" gets the deny, "control" never does.
	mustKubectl(t, pod("server", image, "netexec, --http-port=8080")+
		pod("client", image, "pause")+pod("control", image, "pause"), "apply", "-f", "-")
	mustKubectl(t, "", "-n", smokeNamespace, "wait", "--for=condition=Ready", "--timeout=120s", "pod", "--all")

	ips := strings.Fields(mustKubectl(t, "", "-n", smokeNamespace, "get", "pod", "server", "-o",
		"jsonpath={.status.podIPs[*].ip}"))
	server := map[string]string{}
	for _, ip := range ips {
		family := "IPv4"
		if strings.Contains(ip, ":") {
			family = "IPv6"
		}
		server[family] = ip
	}
	targets := map[string][]string{}
	for _, family := range []string{"IPv4", "IPv6"} {
		if server[family] == "" {
			t.Fatalf("the server has no %s address: %q", family, ips)
		}
		targets[family] = []string{net.JoinHostPort(server[family], "8080"), net.JoinHostPort(canary[family], port)}
		for _, address := range targets[family] {
			eventually(t, "client", address, true)
		}
	}

	mustKubectl(t, `apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: default-deny, namespace: `+smokeNamespace+`}
spec:
  podSelector: {matchLabels: {app: client}}
  policyTypes: [Egress]
`, "apply", "-f", "-")

	for _, family := range []string{"IPv4", "IPv6"} {
		t.Run(family, func(t *testing.T) {
			t.Parallel()
			for _, address := range targets[family] {
				eventually(t, "client", address, false)
				eventually(t, "control", address, true)
			}
		})
	}
}
