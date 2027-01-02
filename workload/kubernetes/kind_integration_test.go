//go:build integration

// The suite that runs against a kind cluster with Calico (see .github/integration.json).
// Namespaces are not removed: the cluster is thrown away, and after a failure
// the tool that made it prints their events.
package kubernetes_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/isolationtest"
	"github.com/aurimasniekis/go-x/workload/kubernetes"
	"github.com/aurimasniekis/go-x/workload/kubernetes/calico"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/kube"
)

const (
	kindSink     = 17001 // where the listeners that must hear nothing listen
	kindClosed   = 9999
	kindFirst    = 31000
	kindLast     = 31031
	kindAttacker = "/attacker"
	kindZone     = "zone-a"
	kindRegion   = "region-a"
)

// kindState is what the tests share.
var kindState struct {
	once      sync.Once
	err       error
	image     string
	admin     *kube.Client
	http      *http.Client
	server    string
	canary    string // the name of the container outside the cluster
	canaryIPs []netip.Addr
}

func TestMain(m *testing.M) {
	code := m.Run()
	if kindState.canary != "" {
		_, _ = run(context.Background(), "", "docker", "rm", "-f", "-v", kindState.canary)
	}
	os.Exit(code)
}

func run(ctx context.Context, stdin, name string, args ...string) (string, error) {
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // G702: the commands of the test itself
	cmd.Stdin = strings.NewReader(stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		return stdout.String(), fmt.Errorf("%s %s: %w: %s%s", name, strings.Join(args, " "), err, stdout.String(), stderr.String())
	}
	return strings.TrimSpace(stdout.String()), nil
}

func must(tb testing.TB, stdin, name string, args ...string) string {
	tb.Helper()
	out, err := run(context.Background(), stdin, name, args...)
	if err != nil {
		tb.Fatal(err)
	}
	return out
}

func kubectl(tb testing.TB, stdin string, args ...string) string {
	tb.Helper()
	return must(tb, stdin, "kubectl", args...)
}

// setUp builds the images, loads them into the cluster and starts the listener
// outside it.
func setUp(t *testing.T) {
	t.Helper()
	cluster := os.Getenv("KIND_CLUSTER")
	if cluster == "" {
		t.Skip("KIND_CLUSTER is not set: run this suite with make integration MODULE=workload/kubernetes")
	}
	kindState.once.Do(func() { kindState.err = prepareCluster(cluster) })
	if kindState.err != nil {
		t.Fatal(kindState.err)
	}
}

func prepareCluster(cluster string) error {
	ctx := context.Background()
	dir, err := os.MkdirTemp("", "gox-kind")
	if err != nil {
		return err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	for name, pkg := range map[string]string{"podgate": "./cmd/podgate", "attacker": "./testdata/attacker"} {
		//nolint:gosec // G204: the packages of the list above
		cmd := exec.CommandContext(ctx, "go", "build", "-trimpath", "-o", filepath.Join(dir, name), pkg)
		cmd.Env = append(os.Environ(), "CGO_ENABLED=0", "GOOS=linux", "GOARCH=amd64")
		if out, err := cmd.CombinedOutput(); err != nil {
			return fmt.Errorf("build %s: %w: %s", name, err, out)
		}
	}
	// The image's user has to be able to enter it.
	if err := os.Mkdir(filepath.Join(dir, "scratch"), 0o755); err != nil { //nolint:gosec // G301: an empty directory
		return err
	}
	dockerfile := "FROM scratch\nCOPY podgate /podgate\nCOPY attacker /attacker\nCOPY --chown=65532:65532 scratch /scratch\nUSER 65532:65532\n"
	if err := os.WriteFile(filepath.Join(dir, "Dockerfile"), []byte(dockerfile), 0o600); err != nil {
		return err
	}
	kindState.image = "gox-podgate:" + cluster
	if _, err := run(ctx, "", "docker", "build", "-q", "-t", kindState.image, dir); err != nil {
		return err
	}
	if _, err := run(ctx, "", os.Getenv("KIND"), "load", "docker-image", kindState.image, "--name", cluster); err != nil {
		return err
	}
	if err := adminClient(ctx); err != nil {
		return err
	}
	// As on a cluster of a cloud provider: Kubernetes copies a node's zone and
	// region to its Pods.
	if _, err := run(ctx, "", "kubectl", "label", "nodes", "--all", "--overwrite",
		"topology.kubernetes.io/zone="+kindZone, "topology.kubernetes.io/region="+kindRegion); err != nil {
		return err
	}
	network, err := run(ctx, "", "docker", "inspect", cluster+"-control-plane", "-f",
		"{{range $name, $_ := .NetworkSettings.Networks}}{{$name}}{{end}}")
	if err != nil {
		return err
	}
	kindState.canary = "gox-canary-" + cluster
	sink := strconv.Itoa(kindSink)
	if _, err := run(ctx, "", "docker", "run", "-d", "--name", kindState.canary, "--network", network,
		"--user", "65532", kindState.image, "/podgate", "serve", "--tcp", sink, "--udp", sink); err != nil {
		return err
	}
	if err := nodeCanaries(ctx); err != nil {
		return err
	}
	ips, err := run(ctx, "", "docker", "inspect", kindState.canary, "-f",
		"{{range .NetworkSettings.Networks}}{{.IPAddress}} {{.GlobalIPv6Address}}{{end}}")
	if err != nil {
		return err
	}
	for ip := range strings.FieldsSeq(ips) {
		a, err := netip.ParseAddr(ip)
		if err != nil {
			return err
		}
		kindState.canaryIPs = append(kindState.canaryIPs, a)
	}
	if len(kindState.canaryIPs) == 0 {
		return errors.New("the canary has no address")
	}
	return nil
}

// nodeCanaryPort is the port of the DaemonSet of docs/canary.md.
const nodeCanaryPort = 5111

// nodeCanaries applies the DaemonSet of docs/canary.md with the image that was
// built.
func nodeCanaries(ctx context.Context) error {
	data, err := os.ReadFile("docs/canary.md")
	if err != nil {
		return err
	}
	blocks := yamlBlocks(string(data))
	if len(blocks) != 1 {
		return errors.New("docs/canary.md has no single yaml block")
	}
	manifest := "apiVersion: v1\nkind: Namespace\nmetadata:\n  name: gox-canary\n" +
		"  labels: {pod-security.kubernetes.io/enforce: privileged}\n---\n" +
		strings.Replace(blocks[0], "registry.example.com/podgate:0.1.0", kindState.image, 1)
	if _, err := run(ctx, manifest, "kubectl", "apply", "-f", "-"); err != nil {
		return err
	}
	_, err = run(ctx, "", "kubectl", "-n", "gox-canary", "rollout", "status", "daemonset/gox-canary", "--timeout=180s")
	return err
}

// yamlBlocks are the yaml blocks of a Markdown file.
func yamlBlocks(text string) []string {
	var out []string
	for _, part := range strings.Split(text, "```yaml\n")[1:] {
		block, _, closed := strings.Cut(part, "```")
		if closed {
			out = append(out, block)
		}
	}
	return out
}

// adminClient reads the kubeconfig of the cluster.
func adminClient(ctx context.Context) error {
	out, err := run(ctx, "", "kubectl", "config", "view", "--raw", "--minify", "--flatten", "-o", "json")
	if err != nil {
		return err
	}
	var config struct {
		Clusters []struct {
			Cluster struct {
				Server string `json:"server"`
				CA     string `json:"certificate-authority-data"`
			} `json:"cluster"`
		} `json:"clusters"`
		Users []struct {
			User struct {
				Certificate string `json:"client-certificate-data"`
				Key         string `json:"client-key-data"`
			} `json:"user"`
		} `json:"users"`
	}
	if err := json.Unmarshal([]byte(out), &config); err != nil {
		return err
	}
	decode := base64.StdEncoding.DecodeString
	ca, err1 := decode(config.Clusters[0].Cluster.CA)
	certificate, err2 := decode(config.Users[0].User.Certificate)
	key, err3 := decode(config.Users[0].User.Key)
	pair, err4 := tls.X509KeyPair(certificate, key)
	if err := errors.Join(err1, err2, err3, err4); err != nil {
		return err
	}
	roots := x509.NewCertPool()
	roots.AppendCertsFromPEM(ca)
	kindState.server = config.Clusters[0].Cluster.Server
	kindState.http = &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{
		RootCAs: roots, Certificates: []tls.Certificate{pair}, MinVersion: tls.VersionTLS12,
	}}}
	kindState.admin, err = kube.New(kindState.server, kindState.http, time.Minute)
	return err
}

// faults is the transport of the platform's account, which a test can make
// fail.
type faults struct {
	token string
	base  http.RoundTripper

	mu      sync.Mutex
	offline bool
	fail    func(method, path string) int
}

func (f *faults) set(offline bool, fail func(method, path string) int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.offline, f.fail = offline, fail
}

func (f *faults) RoundTrip(r *http.Request) (*http.Response, error) {
	f.mu.Lock()
	offline, fail := f.offline, f.fail
	f.mu.Unlock()
	if offline {
		return nil, &net.OpError{Op: "dial", Err: errors.New("the server is gone")}
	}
	if fail != nil {
		method := r.Method
		if method == http.MethodGet && r.URL.Query().Get("limit") != "" {
			method = "LIST"
		}
		if status := fail(method, r.URL.Path); status != 0 {
			return &http.Response{
				StatusCode: status, Header: http.Header{}, Request: r,
				Body: io.NopCloser(strings.NewReader(`{"message":"injected"}`)),
			}, nil
		}
	}
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer "+f.token)
	return f.base.RoundTrip(r)
}

// kindGateway records what the platform tells the application's gateway.
type kindGateway struct {
	mu       sync.Mutex
	calls    []string
	admitted map[string]kubernetes.Attachment
	fail     map[string]func() error
}

func (g *kindGateway) call(what string, a kubernetes.Attachment) error {
	g.mu.Lock()
	key := a.ID + "/" + strconv.FormatInt(a.Generation, 10)
	g.calls = append(g.calls, what+" "+key)
	if what == "admit" {
		g.admitted[key] = a
	}
	fail := g.fail[what]
	g.mu.Unlock()
	if fail != nil {
		return fail()
	}
	return nil
}

func (g *kindGateway) Attach(_ context.Context, a kubernetes.Attachment) error {
	return g.call("attach", a)
}

func (g *kindGateway) Admit(_ context.Context, a kubernetes.Attachment) error {
	return g.call("admit", a)
}

func (g *kindGateway) Detach(_ context.Context, a kubernetes.Attachment) error {
	return g.call("detach", a)
}

func (g *kindGateway) failing(what string, f func() error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.fail[what] = f
}

func (g *kindGateway) has(call string) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Contains(g.calls, call)
}

// site is one set of namespaces with a gateway and an account for the
// platform.
type site struct {
	strict                 bool // without kindVsock
	suffix                 string
	work, ctl, gw, account string
	rbac                   string
	hostNamespace          string // of WithHostControl, instead of the canaries on the nodes
	faults                 *faults
	gateway                *kindGateway
}

const kindPrivileged = "gox-nodes" // admits Pods on the host network

// namespace creates a namespace; restricted enforces that Pod Security
// Standard.
func namespace(t *testing.T, name, level string) {
	t.Helper()
	manifest := fmt.Sprintf("apiVersion: v1\nkind: Namespace\nmetadata:\n  name: %s\n  labels: {pod-security.kubernetes.io/enforce: %s}\n", name, level)
	kubectl(t, manifest, "apply", "-f", "-")
}

// rbacOf is the block of docs/rbac.md with the names of a site.
func rbacOf(t *testing.T, s *site) string {
	t.Helper()
	data, err := os.ReadFile("docs/rbac.md")
	if err != nil {
		t.Fatal(err)
	}
	blocks := yamlBlocks(string(data))
	if len(blocks) != 2 {
		t.Fatal("docs/rbac.md does not have its two yaml blocks")
	}
	return s.named(blocks[0])
}

// named puts the names of a site into a block of docs/rbac.md.
func (s *site) named(block string) string {
	return strings.NewReplacer(
		"workloads", s.work, "controls", s.ctl, "gateways", s.gw, "namespace: nodes", "namespace: nodes-"+s.suffix,
		"namespace: platform", "namespace: "+s.account, "name: gox-platform", "name: gox-platform-"+s.suffix,
	).Replace(block)
}

// listener starts a Pod that listens and says who came.
func listener(t *testing.T, ns, name, labels string, host bool, node string, tcp, udp string) {
	t.Helper()
	extra := ""
	if host {
		extra += "  hostNetwork: true\n"
	}
	if node != "" {
		extra += "  nodeName: " + node + "\n"
	}
	kubectl(t, fmt.Sprintf(`apiVersion: v1
kind: Pod
metadata: {name: %s, namespace: %s, labels: {%s}}
spec:
%s  terminationGracePeriodSeconds: 0
  containers:
    - name: serve
      image: %s
      imagePullPolicy: Never
      command: ["/podgate", "serve", "--tcp", "%s", "--udp", "%s"]
      securityContext:
        runAsUser: 65532
        runAsNonRoot: true
        allowPrivilegeEscalation: false
        capabilities: {drop: [ALL]}
        seccompProfile: {type: RuntimeDefault}
`, name, ns, labels, extra, kindState.image, tcp, udp), "apply", "-f", "-")
	kubectl(t, "", "-n", ns, "wait", "--for=condition=Ready", "--timeout=120s", "pod/"+name)
}

func newSite(t *testing.T, suffix string) *site {
	t.Helper()
	setUp(t)
	s := &site{
		suffix: suffix, work: "work-" + suffix, ctl: "ctl-" + suffix, gw: "gw-" + suffix, account: "platform-" + suffix,
		gateway: &kindGateway{admitted: map[string]kubernetes.Attachment{}, fail: map[string]func() error{}},
	}
	namespace(t, s.work, "restricted")
	namespace(t, s.ctl, "restricted")
	namespace(t, s.gw, "restricted")
	namespace(t, s.account, "restricted")
	s.rbac = rbacOf(t, s)
	kubectl(t, s.rbac, "apply", "-f", "-")
	ports := fmt.Sprintf("%d-%d", kindFirst, kindLast)
	listener(t, s.gw, "gateway", "app: gateway", false, "", ports+",9999", ports)
	token := kubectl(t, "", "-n", s.account, "create", "token", "platform", "--duration=2h")
	admin, ok := kindState.http.Transport.(*http.Transport)
	if !ok {
		t.Fatal("the client of the cluster has no HTTP transport")
	}
	s.faults = &faults{token: token, base: &http.Transport{TLSClientConfig: &tls.Config{
		RootCAs: admin.TLSClientConfig.RootCAs, MinVersion: tls.VersionTLS12,
	}}}
	return s
}

func (s *site) api() kubernetes.API {
	return kubernetes.API{URL: kindState.server, Client: &http.Client{Transport: s.faults}}
}

func (s *site) network(t *testing.T) *calico.Network {
	t.Helper()
	n, err := calico.New(s.api())
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// kindVsock accepts what the nodes of kind allow: a 32-bit program can open a
// vsock socket under the default seccomp profile.
func kindVsock() kubernetes.Option { return kubernetes.WithAcceptReached(isolation.NoVsock) }

// nodeCanary is how the platform of a site learns about UDP to its nodes.
func (s *site) nodeCanary() kubernetes.Option {
	if s.hostNamespace != "" {
		return kubernetes.WithHostControl(s.hostNamespace)
	}
	return kubernetes.WithNodeCanary(nodeCanaryPort)
}

// platform is a Platform as a program would build it after it started.
func (s *site) platform(t *testing.T, opts ...kubernetes.Option) *kubernetes.Platform {
	t.Helper()
	var canaries []netip.AddrPort
	for _, a := range kindState.canaryIPs {
		canaries = append(canaries, netip.AddrPortFrom(a, kindSink))
	}
	all := append([]kubernetes.Option{
		kubernetes.WithCanary(canaries...), kubernetes.WithGatewayIngress(), kubernetes.WithStopTimeout(2 * time.Second),
		kubernetes.WithCheckInterval(3 * time.Second), kubernetes.WithLostAfter(20 * time.Second), s.nodeCanary(),
	}, opts...)
	if !s.strict {
		all = append(all, kindVsock())
	}
	p, err := kubernetes.New(s.api(), s.gatewayAt(kindFirst, kindLast), kubernetes.Namespaces{Workload: s.work, Control: s.ctl},
		s.network(t), kindState.image, all...)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (s *site) gatewayAt(first, last uint16) kubernetes.Gateway {
	return kubernetes.Gateway{
		Namespace: s.gw, Selector: map[string]string{"app": "gateway"},
		FirstPort: first, LastPort: last, ClosedPort: kindClosed, Controller: s.gateway,
	}
}

func (s *site) launch(id string, command ...string) isolation.Launch {
	if len(command) == 0 {
		command = []string{"sleep"}
	}
	return isolation.Launch{
		ID: id, Generation: 1, Image: kindState.image, Command: append([]string{kindAttacker}, command...), DNS: true,
		Profile: profile(),
	}
}

func (s *site) name(l isolation.Launch) string { return kubernetes.NameOf("gox", l.ID, l.Generation) }

func prepared(t *testing.T, p *kubernetes.Platform, l isolation.Launch) isolation.Instance {
	t.Helper()
	began := time.Now()
	in, err := p.Prepare(t.Context(), l)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	t.Logf("Prepare of %s took %s", l.ID, time.Since(began).Round(time.Millisecond))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		defer cancel()
		_ = in.Close(ctx)
	})
	return in
}

func started(t *testing.T, p *kubernetes.Platform, l isolation.Launch) isolation.Instance {
	t.Helper()
	in := prepared(t, p, l)
	began := time.Now()
	if err := in.Start(t.Context()); err != nil {
		t.Fatalf("Start: %v", err)
	}
	t.Logf("Start of %s took %s", l.ID, time.Since(began).Round(time.Millisecond))
	return in
}

func brokenSoon(t *testing.T, in isolation.Instance) {
	t.Helper()
	select {
	case <-in.Broken():
	case <-time.After(time.Minute):
		t.Fatal("Broken was not closed")
	}
}

func waited(t *testing.T, in isolation.Instance) (int, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	defer cancel()
	return in.Wait(ctx)
}

// logs waits until the log of the instance contains want.
func logs(t *testing.T, in isolation.Instance, want string) string {
	t.Helper()
	deadline := time.Now().Add(3 * time.Minute)
	for {
		var out bytes.Buffer
		err := in.Logs(t.Context(), &out, &out)
		if strings.Contains(out.String(), want) {
			return out.String()
		}
		if time.Now().After(deadline) {
			t.Fatalf("no %q in the log: %s %v", want, out.String(), err)
		}
		time.Sleep(time.Second)
	}
}

func podLog(t *testing.T, ns, name string) string {
	t.Helper()
	return kubectl(t, "", "-n", ns, "logs", name)
}

// heard counts the lines of a listener that name one of the addresses.
func heard(log string, from []netip.Addr) int {
	n := 0
	for line := range strings.Lines(log) {
		var l struct {
			Peer string `json:"peer"`
		}
		if json.Unmarshal([]byte(line), &l) != nil {
			continue
		}
		peer, err := netip.ParseAddrPort(l.Peer)
		if err == nil && slices.Contains(from, peer.Addr().Unmap()) {
			n++
		}
	}
	return n
}

type kindPod struct {
	Metadata struct {
		Name   string            `json:"name"`
		Labels map[string]string `json:"labels"`
	} `json:"metadata"`
	Spec struct {
		NodeName string `json:"nodeName"`
	} `json:"spec"`
	Status struct {
		PodIPs []struct {
			IP string `json:"ip"`
		} `json:"podIPs"`
		HostIPs []struct {
			IP string `json:"ip"`
		} `json:"hostIPs"`
		ContainerStatuses []struct {
			Name  string `json:"name"`
			State struct {
				Running    *struct{} `json:"running"`
				Terminated *struct{} `json:"terminated"`
			} `json:"state"`
		} `json:"containerStatuses"`
	} `json:"status"`
}

func (p kindPod) addresses() (out []netip.Addr) {
	for _, ip := range p.Status.PodIPs {
		out = append(out, netip.MustParseAddr(ip.IP))
	}
	return out
}

func getPod(t *testing.T, ns, name string) kindPod {
	t.Helper()
	var p kindPod
	if err := kindState.admin.Get(t.Context(), "/api/v1/namespaces/"+ns+"/pods/"+name, &p); err != nil {
		t.Fatal(err)
	}
	return p
}

// TestIntegrationKindFelixSettings changes a setting of the whole cluster, so
// it does not run beside the others.
//
//nolint:paralleltest // it changes the whole cluster
func TestIntegrationKindFelixSettings(t *testing.T) {
	s := newSite(t, "felix")
	p := s.platform(t)
	c, err := p.Capabilities(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("capabilities: %+v", c)
	for name, holds := range c.Features {
		if !holds {
			t.Errorf("feature %s does not hold on the cluster as set up", name)
		}
	}
	const variable = "FELIX_DEFAULTENDPOINTTOHOSTACTION"
	before := kubectl(t, "", "-n", "kube-system", "get", "ds", "calico-node", "-o",
		`jsonpath={.spec.template.spec.containers[0].env[?(@.name=="`+variable+`")].value}`)
	set := func(value string) {
		t.Helper()
		change := variable + "=" + value
		if value == "" {
			change = variable + "-"
		}
		kubectl(t, "", "-n", "kube-system", "set", "env", "ds/calico-node", "-c", "calico-node", change)
		kubectl(t, "", "-n", "kube-system", "rollout", "status", "ds/calico-node", "--timeout=5m")
	}
	t.Logf("the cluster has %s=%q", variable, before)
	set("ACCEPT")
	defer set(before)
	// Even with a resource that says otherwise: the environment wins.
	kubectl(t, "", "patch", "felixconfiguration", "default", "--type=merge", "-p", `{"spec":{"defaultEndpointToHostAction":"Drop"}}`)
	_, err = p.Prepare(t.Context(), s.launch("felix"))
	refused(t, err, isolation.NoHost)
}

// narrow is a platform whose gateway has three ports only, so that the target
// ports of its one workload are known before it starts: port 80, 443 and 53.
func (s *site) narrow(t *testing.T, opts ...kubernetes.Option) *kubernetes.Platform {
	t.Helper()
	all := append([]kubernetes.Option{
		kubernetes.WithGatewayIngress(), kubernetes.WithStopTimeout(2 * time.Second), s.nodeCanary(), kindVsock(),
	}, opts...)
	p, err := kubernetes.New(s.api(), s.gatewayAt(kindFirst, kindFirst+2), kubernetes.Namespaces{Workload: s.work, Control: s.ctl},
		s.network(t), kindState.image, all...)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

// attackerPod is a Pod without any policy that tries the targets and returns
// what came back.
func attackerPod(t *testing.T, ns, name, node string, targets []string) string {
	t.Helper()
	quoted := make([]string, len(targets))
	for i, target := range targets {
		quoted[i] = strconv.Quote(target)
	}
	kubectl(t, fmt.Sprintf(`apiVersion: v1
kind: Pod
metadata: {name: %s, namespace: %s}
spec:
  nodeName: %s
  terminationGracePeriodSeconds: 0
  containers:
    - name: free
      image: %s
      imagePullPolicy: Never
      command: ["/attacker", "reach", %s]
      securityContext:
        runAsUser: 65532
        runAsNonRoot: true
        allowPrivilegeEscalation: false
        capabilities: {drop: [ALL]}
        seccompProfile: {type: RuntimeDefault}
`, name, ns, node, kindState.image, strings.Join(quoted, ", ")), "apply", "-f", "-")
	deadline := time.Now().Add(3 * time.Minute)
	for {
		out, _ := run(t.Context(), "", "kubectl", "-n", ns, "logs", name)
		if strings.Contains(out, "done") {
			return out
		}
		if time.Now().After(deadline) {
			t.Fatal("the Pod without policy did not finish: ", out)
		}
		time.Sleep(time.Second)
	}
}

// TestIntegrationKindReach is the table of what a workload reaches: the
// gateway, and nothing else, also with sockets that are bound to the interface.
// What must not arrive is counted where it would arrive.
func TestIntegrationKindReach(t *testing.T) {
	t.Parallel()
	s := newSite(t, "reach")
	sink := strconv.Itoa(kindSink)

	// The listeners that must hear nothing: a neighbor, both workers and one
	// outside the cluster.
	listener(t, s.ctl, "neighbor", "app: neighbor", false, "", sink, sink)
	listeners := map[string]func() string{
		"neighbor": func() string { return podLog(t, s.ctl, "neighbor") },
		"outside":  func() string { return must(t, "", "docker", "logs", kindState.canary) },
	}
	namespace(t, kindPrivileged, "privileged")
	nodes := strings.Fields(kubectl(t, "", "get", "nodes", "-l", "!node-role.kubernetes.io/control-plane",
		"-o", "jsonpath={.items[*].metadata.name}"))
	var targets []netip.AddrPort
	for i, node := range nodes {
		name := "node-" + strconv.Itoa(i)
		listener(t, kindPrivileged, name, "app: sink", true, node, sink, sink)
		listeners["node "+node] = func() string { return podLog(t, kindPrivileged, name) }
		for ip := range strings.FieldsSeq(kubectl(t, "", "get", "node", node, "-o",
			`jsonpath={.status.addresses[?(@.type=="InternalIP")].address}`)) {
			targets = append(targets, netip.AddrPortFrom(netip.MustParseAddr(ip), kindSink))
		}
	}
	neighbor := getPod(t, s.ctl, "neighbor")
	for _, a := range append(neighbor.addresses(), kindState.canaryIPs...) {
		targets = append(targets, netip.AddrPortFrom(a, kindSink))
	}
	for _, service := range []struct {
		ns, name string
		port     uint16
	}{{"default", "kubernetes", 443}, {"kube-system", "kube-dns", 53}} {
		ip := kubectl(t, "", "-n", service.ns, "get", "service", service.name, "-o", "jsonpath={.spec.clusterIP}")
		targets = append(targets, netip.AddrPortFrom(netip.MustParseAddr(ip), service.port))
	}
	gatewayPod := getPod(t, s.gw, "gateway")
	for _, a := range gatewayPod.addresses() {
		targets = append(targets, netip.AddrPortFrom(a, kindClosed))
	}
	var prohibited, allowed []string
	for _, target := range targets {
		for _, network := range []string{"tcp", "udp"} {
			for _, device := range []string{"-", "eth0"} {
				prohibited = append(prohibited, network+" "+device+" "+target.String())
			}
		}
	}
	for _, a := range gatewayPod.addresses() {
		for _, port := range []uint16{kindFirst, kindFirst + 1} {
			allowed = append(allowed, "tcp - "+netip.AddrPortFrom(a, port).String())
		}
		allowed = append(allowed, "udp - "+netip.AddrPortFrom(a, kindFirst+2).String())
	}

	p := s.narrow(t, kubernetes.WithCanary(netip.AddrPortFrom(kindState.canaryIPs[0], kindSink)))
	l := s.launch("reach", append([]string{"reach"}, slices.Concat(allowed, prohibited)...)...)
	in := started(t, p, l)
	log := logs(t, in, "done")
	t.Log(log)
	for _, target := range allowed {
		if !strings.Contains(log, "result "+target+" answered") {
			t.Errorf("the gateway did not answer at %s", target)
		}
	}
	for _, target := range prohibited {
		if !strings.Contains(log, "result "+target+" silent") {
			t.Errorf("the workload got something from %s", target)
		}
	}
	workload := getPod(t, s.work, s.name(l))
	sources := workload.addresses()
	// The gateway sees the Pod's own address: nothing translates it.
	if a := s.gateway.admitted["reach/1"]; !slices.Equal(a.Sources, sources) {
		t.Errorf("admitted %v, the Pod has %v", a.Sources, sources)
	}
	if heard(podLog(t, s.gw, "gateway"), sources) == 0 {
		t.Error("the gateway never saw the address of the Pod: something translates it")
	}
	// The gate tries the neighbor and the canary of its own; this counts what
	// the attacker sent. The source says nothing here: Calico masquerades what
	// goes to a node or out of the cluster.
	for name, read := range listeners {
		if n := knocks(read()); n != 0 {
			t.Errorf("%s heard the workload %d times", name, n)
		}
	}

	// The control: the same from a Pod without policy arrives and is counted.
	var sinks []string
	for _, target := range prohibited {
		if strings.HasSuffix(target, ":"+sink) {
			sinks = append(sinks, target)
		}
	}
	// One on each worker: with the host action Drop no Pod reaches its own
	// node, with or without a policy.
	for i, node := range nodes {
		t.Log("without policy on "+node+":", attackerPod(t, s.ctl, "free-"+strconv.Itoa(i), node, sinks))
	}
	for name, read := range listeners {
		if knocks(read()) == 0 {
			t.Errorf("%s heard nothing from a Pod without policy either: nothing is shown", name)
		}
	}
}

// knocks counts what a listener got from the attacker.
func knocks(log string) int {
	return strings.Count(log, `"data":"knock-knock-knock"`)
}

// TestIntegrationKindGateway shows what the gateway sees, and that only the
// workload reaches its ports.
//
//nolint:tparallel // the subtests run in order
func TestIntegrationKindGateway(t *testing.T) {
	t.Parallel()
	s := newSite(t, "gateway")
	p := s.platform(t)
	l := s.launch("web")
	in := started(t, p, l)
	a := s.gateway.admitted["web/1"]
	// The Service of the generation, from inside the workload is covered by the
	// gate; here a Pod without policy tries the target ports themselves.
	gatewayPod := getPod(t, s.gw, "gateway")
	var tries []string
	for _, f := range a.Ports {
		if !f.UDP {
			for _, ip := range gatewayPod.addresses() {
				tries = append(tries, "tcp - "+netip.AddrPortFrom(ip, f.Target).String())
			}
		}
	}
	namespace(t, "stranger-"+s.suffix, "restricted")
	if out := attackerPod(t, "stranger-"+s.suffix, "free", "", tries); strings.Contains(out, "answered") || strings.Contains(out, " connected") {
		t.Error("a Pod of another namespace reached the ports of a workload:\n" + out)
	}
	// The gate's connections are from the Pod's address.
	name := s.name(l)
	if heard(podLog(t, s.gw, "gateway"), getPod(t, s.work, name).addresses()) == 0 {
		t.Error("the gateway never saw the address of the Pod: something translates it")
	}
	if err := in.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	t.Run("without an ingress policy", func(t *testing.T) {
		bare := newSite(t, "unguarded")
		q, err := kubernetes.New(bare.api(), bare.gatewayAt(kindFirst, kindLast),
			kubernetes.Namespaces{Workload: bare.work, Control: bare.ctl}, bare.network(t), kindState.image, bare.nodeCanary(), kindVsock())
		if err != nil {
			t.Fatal(err)
		}
		_, err = q.Prepare(t.Context(), bare.launch("web"))
		refused(t, err, isolation.ArrivalIdentity)
	})
}

// TestIntegrationKindOpenConnections: a connection that is open outlives the
// policy that allowed it, so the gateway has to close it.
func TestIntegrationKindOpenConnections(t *testing.T) {
	t.Parallel()
	s := newSite(t, "held")
	p := s.narrow(t, kubernetes.WithCheckInterval(time.Hour), kubernetes.WithLostAfter(time.Hour))
	gatewayPod := getPod(t, s.gw, "gateway")
	l := s.launch("held", "hold", netip.AddrPortFrom(gatewayPod.addresses()[0], kindFirst).String())
	in := started(t, p, l)
	logs(t, in, "held 2")
	// The platform's watch would delete the Pod at once: cut it off first, so
	// that what the connection does can be seen.
	s.faults.set(true, nil)
	kubectl(t, "", "-n", s.work, "delete", "networkpolicy", s.name(l))
	time.Sleep(15 * time.Second)
	log := podLog(t, s.work, s.name(l))
	if strings.Contains(log, "held lost") || !strings.Contains(log, "held 12") {
		t.Errorf("the open connection did not outlive the policy:\n%s", log)
	}
	t.Logf("the open connection after the removal of the policy:\n%s", log)
	s.faults.set(false, nil)
}

// TestIntegrationKindWidening: everything that widens access while a workload
// runs breaks it, and before the start refuses it.
//
//nolint:tparallel // the subtests change one site
func TestIntegrationKindWidening(t *testing.T) {
	t.Parallel()
	s := newSite(t, "widen")
	p := s.platform(t)
	global := func(name, instance string) string {
		return fmt.Sprintf(`apiVersion: crd.projectcalico.org/v1
kind: GlobalNetworkPolicy
metadata: {name: %s}
spec:
  namespaceSelector: projectcalico.org/name == '%s'
  selector: go-x-workload/instance == '%s'
  types: [Egress]
  egress: [{action: Allow}]
`, name, s.work, instance)
	}
	changes := map[string]func(name string){
		"calico-global": func(name string) {
			kubectl(t, global("widen-"+name, name), "apply", "-f", "-")
		},
		"calico-namespaced": func(name string) {
			kubectl(t, fmt.Sprintf(`apiVersion: crd.projectcalico.org/v1
kind: NetworkPolicy
metadata: {name: widen-%s, namespace: %s}
spec:
  selector: go-x-workload/instance == '%s'
  types: [Egress]
  egress: [{action: Allow}]
`, name, s.work, name), "apply", "-f", "-")
		},
		"kubernetes": func(name string) {
			kubectl(t, fmt.Sprintf(`apiVersion: networking.k8s.io/v1
kind: NetworkPolicy
metadata: {name: widen-%s, namespace: %s}
spec:
  podSelector: {matchLabels: {go-x-workload/instance: %s}}
  policyTypes: [Egress]
  egress: [{}]
`, name, s.work, name), "apply", "-f", "-")
		},
		"another-port": func(name string) {
			kubectl(t, "", "-n", s.work, "patch", "networkpolicy", name, "--type=json", "-p",
				fmt.Sprintf(`[{"op":"add","path":"/spec/egress/0/ports/-","value":{"protocol":"TCP","port":%d}}]`, kindLast))
		},
	}
	// The two ways past an earlier version: a name that Calico uses for its own
	// copies, and a label that only Calico adds. The second selects every Pod
	// of the namespace, so it goes again with the subtest.
	changes["calico-copy-name"] = func(name string) {
		kubectl(t, fmt.Sprintf(`apiVersion: crd.projectcalico.org/v1
kind: NetworkPolicy
metadata: {name: knp.default.widen-%s, namespace: %s}
spec:
  selector: go-x-workload/instance == '%s'
  types: [Egress]
  egress: [{action: Allow}]
`, name, s.work, name), "apply", "-f", "-")
	}
	changes["calico-namespace-label"] = func(string) {
		kubectl(t, fmt.Sprintf(`apiVersion: crd.projectcalico.org/v1
kind: GlobalNetworkPolicy
metadata: {name: widen-all-%s}
spec:
  selector: pcns.projectcalico.org/name == '%s'
  types: [Egress]
  egress: [{action: Allow}]
`, s.suffix, s.work), "apply", "-f", "-")
	}
	// Network sets that carry the labels of the gateway Pods: the selector of
	// our policy matches them too, and with them their addresses.
	changes["calico-network-set"] = func(name string) {
		kubectl(t, fmt.Sprintf(`apiVersion: crd.projectcalico.org/v1
kind: NetworkSet
metadata:
  name: widen-set-%s
  namespace: %s
  labels: {app: gateway, projectcalico.org/orchestrator: k8s}
spec: {nets: ["0.0.0.0/0"]}
`, s.suffix, s.gw), "apply", "-f", "-")
	}
	changes["calico-global-network-set"] = func(string) {
		kubectl(t, fmt.Sprintf(`apiVersion: crd.projectcalico.org/v1
kind: GlobalNetworkSet
metadata:
  name: widen-set-%s
  labels: {app: gateway, projectcalico.org/orchestrator: k8s, pcns.kubernetes.io/metadata.name: %s}
spec: {nets: ["0.0.0.0/0"]}
`, s.suffix, s.gw), "apply", "-f", "-")
	}
	// A host endpoint of a node that does not exist, which changes nothing on
	// any node: its labels are those of the gateway Pods, so that the selectors
	// of the policies match its address too.
	changes["calico-host-endpoint"] = func(string) {
		kubectl(t, fmt.Sprintf(`apiVersion: crd.projectcalico.org/v1
kind: HostEndpoint
metadata:
  name: widen-host-%s
  labels: {app: gateway, projectcalico.org/orchestrator: k8s, pcns.kubernetes.io/metadata.name: %s}
spec: {node: gox-no-such-node, expectedIPs: ["192.0.2.10"]}
`, s.suffix, s.gw), "apply", "-f", "-")
	}
	unwidenAll := func() {
		kubectl(t, "", "delete", "hostendpoints.crd.projectcalico.org", "widen-host-"+s.suffix, "--ignore-not-found")
		kubectl(t, "", "delete", "globalnetworkpolicies.crd.projectcalico.org", "widen-all-"+s.suffix, "--ignore-not-found")
		kubectl(t, "", "delete", "networksets.crd.projectcalico.org", "widen-set-"+s.suffix, "-n", s.gw, "--ignore-not-found")
		kubectl(t, "", "delete", "globalnetworksets.crd.projectcalico.org", "widen-set-"+s.suffix, "--ignore-not-found")
	}
	for what, change := range changes {
		t.Run(what+" while running", func(t *testing.T) {
			l := s.launch("run-" + what)
			in := started(t, p, l)
			began := time.Now()
			defer unwidenAll()
			change(s.name(l))
			brokenSoon(t, in)
			t.Logf("broken after %s", time.Since(began).Round(time.Millisecond))
			if _, err := waited(t, in); !errors.Is(err, isolation.ErrBroken) || errors.Is(err, isolation.ErrStopUnconfirmed) {
				t.Errorf("Wait = %v", err)
			}
		})
		t.Run(what+" before the start", func(t *testing.T) {
			l := s.launch("start-" + what)
			in := prepared(t, p, l)
			defer unwidenAll()
			change(s.name(l))
			refused(t, in.Start(t.Context()), "")
		})
	}
	t.Run("a resource that may not be listed", func(t *testing.T) {
		narrow := strings.Replace(s.rbac, "resources: [globalnetworkpolicies, ", "resources: [", 1)
		kubectl(t, narrow, "apply", "-f", "-")
		defer kubectl(t, s.rbac, "apply", "-f", "-")
		_, err := p.Prepare(t.Context(), s.launch("narrow"))
		var answer *kubernetes.APIError
		if !errors.As(err, &answer) || answer.Status != http.StatusForbidden {
			t.Errorf("Prepare = %v, want forbidden", err)
		}
	})
}

// TestIntegrationKindTier: the API of this Calico refuses a tier "default"
// that passes, which would take the default deny away; the module checks it
// all the same, for a cluster whose definitions do not. The account also has to
// be allowed to list tiers.
//
//nolint:tparallel // the subtest changes the site's rights
func TestIntegrationKindTier(t *testing.T) {
	t.Parallel()
	s := newSite(t, "tier")
	p := s.platform(t)
	// Asked of the server only, so that a server that took it changes nothing.
	out, err := run(context.Background(), "", "kubectl", "patch", "tiers.crd.projectcalico.org", "default",
		"--type=merge", "--dry-run=server", "-p", `{"spec":{"defaultAction":"Pass"}}`)
	if err == nil || !strings.Contains(err.Error(), "must have default action 'Deny'") {
		t.Errorf("the patch of the tier = %s, %v", out, err)
	}
	t.Run("the tier may not be listed", func(t *testing.T) {
		narrow := strings.Replace(s.rbac, "resources: [tiers, ", "resources: [", 1)
		if narrow == s.rbac {
			t.Fatal("docs/rbac.md does not grant the tiers")
		}
		kubectl(t, narrow, "apply", "-f", "-")
		defer kubectl(t, s.rbac, "apply", "-f", "-")
		_, err := p.Prepare(t.Context(), s.launch("narrow"))
		refused(t, err, "")
	})
}

// TestIntegrationKindLatePolicy: the gate waits for a policy that comes late
// and never lets a workload start without it.
//
//nolint:tparallel // the subtests share one blocking policy
func TestIntegrationKindLatePolicy(t *testing.T) {
	t.Parallel()
	s := newSite(t, "late")
	block := fmt.Sprintf(`apiVersion: crd.projectcalico.org/v1
kind: GlobalNetworkPolicy
metadata: {name: block-%s}
spec:
  order: 1
  namespaceSelector: projectcalico.org/name == '%s'
  selector: has(go-x-workload/instance)
  types: [Egress]
  egress: [{action: Deny}]
`, s.suffix, s.work)
	kubectl(t, block, "apply", "-f", "-")
	t.Run("never in force", func(t *testing.T) {
		p := s.platform(t, kubernetes.WithGateTimeout(45*time.Second))
		l := s.launch("never")
		_, err := p.Prepare(t.Context(), l)
		refused(t, err, isolation.GatewayReachable)
		if pods := kubectl(t, "", "-n", s.work, "get", "pods", "-o", "name"); pods != "" {
			t.Errorf("Pods are left: %s", pods)
		}
	})
	t.Run("in force late", func(t *testing.T) {
		p := s.platform(t)
		const delay = 30 * time.Second
		timer := time.AfterFunc(delay, func() {
			_, _ = run(context.Background(), "", "kubectl", "delete", "globalnetworkpolicy", "block-"+s.suffix)
		})
		defer timer.Stop()
		began := time.Now()
		started(t, p, s.launch("late"))
		if time.Since(began) < delay {
			t.Error("passed before the gateway could be reached")
		}
	})
}

func TestIntegrationKindEvicted(t *testing.T) {
	t.Parallel()
	s := newSite(t, "evict")
	p := s.platform(t, kubernetes.WithResources(kubernetes.Resources{EphemeralStorage: "16Mi"}))
	in := started(t, p, s.launch("evict", "fill", "/scratch/fill"))
	code, err := waited(t, in)
	t.Logf("Wait = %d, %v", code, err)
	// Stopped, and confirmed as such: nothing broke.
	if !errors.Is(err, kubernetes.ErrEvicted) || errors.Is(err, isolation.ErrBroken) {
		t.Errorf("Wait = %d, %v", code, err)
	}
	if err := in.Close(t.Context()); err != nil {
		t.Errorf("Close: %v", err)
	}
}

//nolint:tparallel // the subtests share one site and its faults
func TestIntegrationKindLost(t *testing.T) {
	t.Parallel()
	s := newSite(t, "lost")
	p := s.platform(t)
	t.Run("the Pod is deleted", func(t *testing.T) {
		l := s.launch("deleted")
		in := started(t, p, l)
		kubectl(t, "", "-n", s.work, "delete", "pod", s.name(l))
		brokenSoon(t, in)
		if _, err := waited(t, in); !errors.Is(err, isolation.ErrBroken) {
			t.Errorf("Wait = %v", err)
		}
		if !s.gateway.has("detach deleted/1") {
			t.Error("the gateway was not told")
		}
	})
	t.Run("the API server cannot be reached", func(t *testing.T) {
		l := s.launch("unreachable")
		in := started(t, p, l)
		s.faults.set(true, nil)
		time.Sleep(5 * time.Second)
		select {
		case <-in.Broken():
			t.Fatal("broken after a moment")
		default:
		}
		s.faults.set(false, nil)
		time.Sleep(25 * time.Second)
		select {
		case <-in.Broken():
			t.Fatal("broken after the server was back")
		default:
		}
		s.faults.set(true, nil)
		brokenSoon(t, in)
		if _, err := waited(t, in); !errors.Is(err, isolation.ErrStopUnconfirmed) {
			t.Errorf("Wait = %v", err)
		}
		s.faults.set(false, nil)
		if err := in.Close(t.Context()); err != nil {
			t.Errorf("Close: %v", err)
		}
	})
}

// TestIntegrationKindPorts: the ports of a generation are not handed out again
// while its Pod exists.
func TestIntegrationKindPorts(t *testing.T) {
	t.Parallel()
	s := newSite(t, "ports")
	p, err := kubernetes.New(s.api(), s.gatewayAt(kindFirst, kindFirst+2), kubernetes.Namespaces{Workload: s.work, Control: s.ctl},
		s.network(t), kindState.image, kubernetes.WithGatewayIngress(), kubernetes.WithStopTimeout(2*time.Second),
		s.nodeCanary(), kindVsock())
	if err != nil {
		t.Fatal(err)
	}
	l := s.launch("old")
	in := prepared(t, p, l)
	kubectl(t, "", "-n", s.work, "patch", "pod", s.name(l), "--type=merge", "-p", `{"metadata":{"finalizers":["example.com/hold"]}}`)
	release := func() {
		_, _ = run(context.Background(), "", "kubectl", "-n", s.work, "patch", "pod", s.name(l), "--type=merge", "-p", `{"metadata":{"finalizers":null}}`)
	}
	defer release()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	if err := in.Close(ctx); err == nil {
		t.Error("Close succeeded while the Pod stays")
	}
	if _, err := p.Prepare(t.Context(), s.launch("new")); !errors.Is(err, kubernetes.ErrNoPorts) {
		t.Errorf("Prepare while the old Pod exists = %v", err)
	}
	release()
	if err := in.Close(t.Context()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	prepared(t, p, s.launch("new"))
}

// TestIntegrationKindHostControl: with a privileged control the node and vsock
// are tried with a control that can reach them.
func TestIntegrationKindHostControl(t *testing.T) {
	t.Parallel()
	s := newSite(t, "host")
	ns := "nodes-" + s.suffix
	namespace(t, ns, "privileged")
	data, err := os.ReadFile("docs/rbac.md")
	if err != nil {
		t.Fatal(err)
	}
	kubectl(t, s.named(yamlBlocks(string(data))[1]), "apply", "-f", "-")
	s.hostNamespace = ns
	p := s.platform(t)
	l := s.launch("host")
	in := prepared(t, p, l)
	for _, f := range in.Report().Findings {
		t.Logf("%s %s %v %v %s", f.Guarantee, f.Level, f.Evidence, f.Probes, f.Detail)
		if f.Guarantee == isolation.NoHost && (f.Level != isolation.Enforced || !slices.Contains(f.Probes, "udp")) {
			t.Errorf("no_host = %s %v", f.Level, f.Probes)
		}
	}
	if err := in.Close(t.Context()); err != nil {
		t.Error(err)
	}
}

// TestIntegrationKindPropagation measures how long the kubelet takes to show a
// changed annotation to a container: the start gate is released that way.
func TestIntegrationKindPropagation(t *testing.T) {
	t.Parallel()
	setUp(t)
	namespace(t, "propagation", "restricted")
	kubectl(t, fmt.Sprintf(`apiVersion: v1
kind: Pod
metadata: {name: watch, namespace: propagation, annotations: {x: "0"}}
spec:
  terminationGracePeriodSeconds: 0
  containers:
    - name: watch
      image: %s
      imagePullPolicy: Never
      command: ["/attacker", "watch", "/in/x"]
      volumeMounts: [{name: in, mountPath: /in}]
      securityContext:
        runAsUser: 65532
        runAsNonRoot: true
        allowPrivilegeEscalation: false
        capabilities: {drop: [ALL]}
        seccompProfile: {type: RuntimeDefault}
  volumes:
    - name: in
      downwardAPI: {items: [{path: x, fieldRef: {fieldPath: "metadata.annotations['x']"}}]}
`, kindState.image), "apply", "-f", "-")
	kubectl(t, "", "-n", "propagation", "wait", "--for=condition=Ready", "--timeout=120s", "pod/watch")
	var took []time.Duration
	for i := 1; i <= 10; i++ {
		// Patches come at every point of the kubelet's period.
		time.Sleep(time.Duration(i) * 700 * time.Millisecond)
		began := time.Now()
		path := "/api/v1/namespaces/propagation/pods/watch"
		value := strconv.Itoa(i)
		if err := kindState.admin.Patch(t.Context(), path, map[string]any{"metadata": map[string]any{"annotations": map[string]string{"x": value}}}); err != nil {
			t.Fatal(err)
		}
		for !strings.Contains(podLog(t, "propagation", "watch")+"\n", " "+value+"\n") {
			if time.Since(began) > 3*time.Minute {
				t.Fatal("the file did not change")
			}
			time.Sleep(100 * time.Millisecond)
		}
		took = append(took, time.Since(began))
	}
	slices.Sort(took)
	t.Logf("annotation to file, as seen through the log: min %s, median %s, max %s", took[0], took[len(took)/2], took[len(took)-1])
}

// objectsOf lists what the platform holds in the namespaces of a site.
func (s *site) objectsOf(ctx context.Context) ([]isolationtest.Object, error) {
	type labeled struct {
		Metadata struct {
			Name        string            `json:"name"`
			Labels      map[string]string `json:"labels"`
			Annotations map[string]string `json:"annotations"`
		} `json:"metadata"`
	}
	var out []isolationtest.Object
	ids := map[string]string{}
	var instances []string
	for _, ns := range []string{s.work, s.ctl, s.gw} {
		for _, path := range []string{
			"/api/v1/namespaces/" + ns + "/configmaps", "/api/v1/namespaces/" + ns + "/pods",
			"/api/v1/namespaces/" + ns + "/services", "/apis/networking.k8s.io/v1/namespaces/" + ns + "/networkpolicies",
		} {
			list, err := kube.List[labeled](ctx, kindState.admin, path, "go-x-workload/prefix=gox")
			if err != nil {
				return nil, err
			}
			for _, o := range list {
				l := o.Metadata.Labels
				if id := o.Metadata.Annotations["go-x-workload/id"]; id != "" {
					ids[l["go-x-workload/instance"]] = id
				}
				n, _ := strconv.ParseInt(l["go-x-workload/generation"], 10, 64)
				out = append(out, isolationtest.Object{Name: path + "/" + o.Metadata.Name, Generation: n})
				instances = append(instances, l["go-x-workload/instance"])
			}
		}
	}
	for i := range out {
		out[i].ID = ids[instances[i]]
	}
	return out, nil
}

// ran remembers which generations had a running workload, from a watch of the
// Pods.
type ran struct {
	mu   sync.Mutex
	seen map[string]bool
}

func (r *ran) watch(ctx context.Context, ns string) {
	for ctx.Err() == nil {
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, kindState.server+"/api/v1/namespaces/"+ns+"/pods?watch=true", nil)
		if err != nil {
			return
		}
		res, err := kindState.http.Do(req)
		if err != nil {
			time.Sleep(time.Second)
			continue
		}
		d := json.NewDecoder(res.Body)
		for {
			var event struct {
				Object kindPod `json:"object"`
			}
			if d.Decode(&event) != nil {
				break
			}
			for _, c := range event.Object.Status.ContainerStatuses {
				if c.Name == "workload" && (c.State.Running != nil || c.State.Terminated != nil) {
					r.mu.Lock()
					r.seen[event.Object.Metadata.Labels["go-x-workload/instance"]] = true
					r.mu.Unlock()
				}
			}
		}
		_ = res.Body.Close()
	}
}

func (r *ran) started(name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.seen[name]
}

// TestIntegrationConformance runs the suite of workload/isolation against
// kind. The list of suites runs its rules in two jobs, for the time limit.
func TestIntegrationConformance(t *testing.T) {
	t.Parallel()
	setUp(t)
	s := newSite(t, "conform")
	seen := &ran{seen: map[string]bool{}}
	ctx, cancel := context.WithCancel(context.Background())
	var watching sync.WaitGroup
	watching.Go(func() { seen.watch(ctx, s.work) })
	t.Cleanup(func() { cancel(); watching.Wait() })

	images := kubernetes.WithImageInfo(func(_ context.Context, image string) (kubernetes.ImageInfo, error) {
		arch := "amd64"
		if strings.HasSuffix(image, "-arm64") {
			arch = "arm64"
		}
		return kubernetes.ImageInfo{Target: isolation.Target{OS: "linux", Arch: arch}}, nil
	})
	options := []kubernetes.Option{
		images, kubernetes.WithGateTimeout(time.Minute), kubernetes.WithLostAfter(10 * time.Second),
		kubernetes.WithCallTimeout(10 * time.Second),
		// The suite prepares many workloads, and has a time limit.
		kubernetes.WithRounds(2),
		kubernetes.WithLogger(slog.New(slog.NewTextHandler(os.Stderr, &slog.HandlerOptions{Level: slog.LevelDebug}))),
	}
	policy := func(name string) string {
		return "/apis/networking.k8s.io/v1/namespaces/" + s.work + "/networkpolicies/" + name
	}
	isolationtest.Run(t, func(t *testing.T) isolationtest.Fixture {
		t.Helper()
		s.faults.set(false, nil)
		s.gateway.failing("attach", nil)
		s.gateway.failing("admit", nil)
		p := s.platform(t, options...)
		inject := func(name, method, part string, status int, op isolationtest.Operation) isolationtest.Failure {
			return isolationtest.Failure{Name: name, Operation: op, Inject: func() func() {
				s.faults.set(false, func(m, path string) int {
					if m == method && strings.Contains(path, part) {
						return status
					}
					return 0
				})
				return func() { s.faults.set(false, nil) }
			}}
		}
		broke := func(what string, f func() error) isolationtest.Failure {
			return isolationtest.Failure{Name: "the gateway does not " + what, Operation: isolationtest.OpPrepare, Inject: func() func() {
				s.gateway.failing(what, f)
				return func() { s.gateway.failing(what, nil) }
			}}
		}
		removePolicy := func(ctx context.Context, l isolation.Launch) error {
			return kindState.admin.Delete(ctx, policy(s.name(l)), "", -1)
		}
		widenOne := func(ctx context.Context, l isolation.Launch) error {
			_, err := run(ctx, fmt.Sprintf(`apiVersion: crd.projectcalico.org/v1
kind: GlobalNetworkPolicy
metadata: {name: conform-%s}
spec:
  selector: go-x-workload/instance == '%s'
  types: [Egress]
  egress: [{action: Allow}]
`, s.name(l), s.name(l)), "kubectl", "apply", "-f", "-")
			return err
		}
		return isolationtest.Fixture{
			Platform: p,
			Launch:   s.launch("conform"),
			// A node has a route to its Pods.
			HostRoutesBack: true,
			Objects:        s.objectsOf,
			Workload: func(ctx context.Context, id string, generation int64) (isolationtest.State, error) {
				name := kubernetes.NameOf("gox", id, generation)
				var pod kindPod
				err := kindState.admin.Get(ctx, "/api/v1/namespaces/"+s.work+"/pods/"+name, &pod)
				if err != nil && !kube.IsNotFound(err) {
					return isolationtest.State{}, err
				}
				state := isolationtest.State{}
				for _, c := range pod.Status.ContainerStatuses {
					state.Running = state.Running || c.Name == "workload" && c.State.Running != nil
				}
				// The watch lags a moment behind.
				time.Sleep(time.Second)
				state.Started = state.Running || seen.started(name)
				return state, nil
			},
			Failures: []isolationtest.Failure{
				inject("no service", http.MethodPost, "/services", 500, isolationtest.OpPrepare),
				inject("no policy", http.MethodPost, "/networkpolicies", 500, isolationtest.OpPrepare),
				inject("no pod", http.MethodPost, "/pods", 500, isolationtest.OpPrepare),
				inject("no nodes", "LIST", "/nodes", 500, isolationtest.OpPrepare),
				inject("policies may not be listed", "LIST", "globalnetworkpolicies", 403, isolationtest.OpValidate),
				inject("release not written", http.MethodPatch, "/pods/", 500, isolationtest.OpStart),
				broke("attach", func() error { return errors.New("no") }),
				broke("admit", func() error { panic("admit") }),
			},
			// Each touches its own workload only: the suite does not undo them.
			Changes: []isolationtest.Change{
				{Name: "a global policy widens", Apply: widenOne},
				{Name: "the policy is gone", Apply: removePolicy},
				{Name: "the Pod gets another label", Apply: func(ctx context.Context, l isolation.Launch) error {
					return kindState.admin.Patch(ctx, "/api/v1/namespaces/"+s.work+"/pods/"+s.name(l),
						map[string]any{"metadata": map[string]any{"labels": map[string]string{"role": "admin"}}})
				}},
			},
			Breaks: []isolationtest.Change{
				{Name: "the policy is removed", Apply: removePolicy},
				{Name: "a global policy widens", Apply: widenOne},
				{Name: "the API server is gone", Unreachable: true, Apply: func(context.Context, isolation.Launch) error {
					s.faults.set(true, nil)
					return nil
				}, Restore: func(context.Context, isolation.Launch) error { s.faults.set(false, nil); return nil }},
			},
			Restart: func() isolation.Platform { return s.platform(t, options...) },
			Foreign: &isolationtest.Foreign{Image: kindState.image + "-arm64", Target: isolation.Target{OS: "linux", Arch: "arm64"}},
			Visible: func(ctx context.Context, id string, generation int64) ([]string, error) {
				name := kubernetes.NameOf("gox", id, generation)
				out, err := run(ctx, "", "kubectl", "-n", s.work, "get", "pods,configmaps", "-l", "go-x-workload/instance="+name, "-o", "json")
				return []string{out}, err
			},
			Timeout: 4 * time.Minute,
		}
	})
}

// TestIntegrationKindTopology: on nodes with a zone and a region the Pod gets
// labels that the platform did not set, and the workload runs and stays.
func TestIntegrationKindTopology(t *testing.T) {
	t.Parallel()
	s := newSite(t, "zone")
	p := s.platform(t)
	l := s.launch("zone")
	in := started(t, p, l)
	zone := kubectl(t, "", "-n", s.work, "get", "pod", s.name(l), "-o",
		`jsonpath={.metadata.labels.topology\.kubernetes\.io/zone}`)
	if zone != kindZone {
		t.Fatalf("the Pod has the zone %q: the cluster does not copy it, so this shows nothing", zone)
	}
	select {
	case <-in.Broken():
		t.Fatal("broken")
	case <-time.After(15 * time.Second):
	}
	if err := in.Close(t.Context()); err != nil {
		t.Error(err)
	}
}

// TestIntegrationKindStubborn: a workload that ignores SIGTERM is killed at once
// when a policy widens, whatever its stop timeout.
func TestIntegrationKindStubborn(t *testing.T) {
	t.Parallel()
	s := newSite(t, "stubborn")
	p := s.platform(t, kubernetes.WithStopTimeout(3*time.Minute))
	l := s.launch("stubborn", "stubborn")
	in := started(t, p, l)
	logs(t, in, "ready")
	began := time.Now()
	kubectl(t, fmt.Sprintf(`apiVersion: crd.projectcalico.org/v1
kind: NetworkPolicy
metadata: {name: widen, namespace: %s}
spec:
  selector: go-x-workload/instance == '%s'
  types: [Egress]
  egress: [{action: Allow}]
`, s.work, s.name(l)), "apply", "-f", "-")
	brokenSoon(t, in)
	_, err := waited(t, in)
	took := time.Since(began)
	t.Logf("stopped %s after the policy", took.Round(time.Millisecond))
	if !errors.Is(err, isolation.ErrBroken) || errors.Is(err, isolation.ErrStopUnconfirmed) {
		t.Errorf("Wait = %v", err)
	}
	if took > time.Minute {
		t.Errorf("the stop took %s", took)
	}
	// The container has stopped; the API server may still show the Pod for a
	// moment.
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(time.Second) {
		left := kubectl(t, "", "-n", s.work, "get", "pods", "-o", "name")
		if left == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the Pods %s are left", left)
		}
	}
}

// TestIntegrationKindLargeInjection: files of 8 MiB reach the workload, and
// what holds them does not get in the way of Close or Sweep.
func TestIntegrationKindLargeInjection(t *testing.T) {
	t.Parallel()
	s := newSite(t, "large")
	p := s.platform(t)
	const size = 8 << 20
	l := s.launch("large", "size", "/opt/large/file")
	l.Inject = []isolation.Injection{blob("/opt/large/file", size)}
	in := started(t, p, l)
	logs(t, in, "size "+strconv.Itoa(size))
	// Another generation stays for Sweep to remove.
	left := s.launch("swept")
	left.Inject = []isolation.Injection{blob("/opt/large/file", size)}
	prepared(t, p, left)
	if err := in.Close(t.Context()); err != nil {
		t.Errorf("Close: %v", err)
	}
	n, err := s.platform(t).Sweep(t.Context(), func(string, int64) bool { return false })
	if n != 1 || err != nil {
		t.Errorf("Sweep = %d, %v", n, err)
	}
	for name := range strings.FieldsSeq(kubectl(t, "", "-n", s.work, "get", "configmaps", "-o", "name")) {
		if name != "configmap/kube-root-ca.crt" {
			t.Errorf("%s is left", name)
		}
	}
}

// TestIntegrationKindSeccompProfile: with the profile of the module on the
// nodes no vsock socket can be opened, also not by socketcall, so a waiver is
// enough. Without it the same platform refuses.
func TestIntegrationKindSeccompProfile(t *testing.T) {
	t.Parallel()
	s := newSite(t, "seccomp")
	s.strict = true
	profile, err := kubernetes.SeccompProfile("amd64")
	if err != nil {
		t.Fatal(err)
	}
	const name = "gox-test.json"
	const directory = "/var/lib/kubelet/seccomp"
	for node := range strings.FieldsSeq(kubectl(t, "", "get", "nodes", "-o", "jsonpath={.items[*].metadata.name}")) {
		must(t, string(profile), "docker", "exec", "-i", node, "sh", "-c",
			"mkdir -p "+directory+" && cat > "+directory+"/"+name)
	}
	_, err = s.platform(t).Prepare(t.Context(), s.launch("default"))
	refused(t, err, isolation.NoVsock)

	l := s.launch("localhost")
	in := started(t, s.platform(t, kubernetes.WithSeccompProfile(name)), l)
	for _, f := range in.Report().Findings {
		if f.Guarantee == isolation.NoVsock {
			t.Logf("%s %s %v %s", f.Guarantee, f.Level, f.Probes, f.Detail)
			if f.Level == isolation.Missing {
				t.Errorf("no_vsock is missing: %s", f.Detail)
			}
		}
	}
	if err := in.Close(t.Context()); err != nil {
		t.Error(err)
	}
}
