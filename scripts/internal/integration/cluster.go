package integration

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Dataplanes of Calico that a cluster suite can run on.
const (
	IPTables = "iptables"
	NFTables = "nftables"
	EBPF     = "ebpf"
)

// Cluster asks for a throwaway kind cluster with Calico: one control plane and
// two workers, dual-stack, with Felix's defaultEndpointToHostAction set to
// Drop.
type Cluster struct {
	// Dataplanes are the dataplanes the suite runs on: the first on pull
	// requests, all of them nightly and by hand.
	Dataplanes []string `json:"dataplanes"`
	// Images maps an environment variable to an image pinned by digest; every
	// node pulls it and the variable holds its reference.
	Images map[string]string `json:"images,omitempty"`
	// Timeout is the limit of go test, such as "18m"; the default is 15m and
	// the most 18m.
	Timeout string `json:"timeout,omitempty"`
}

// testTimeout is the limit of go test.
func (c *Cluster) testTimeout() string {
	if c == nil || c.Timeout == "" {
		return testTimeout
	}
	return c.Timeout
}

// Pins are the versions a cluster is built from.
type Pins struct {
	// Kind is the kind binary for linux/amd64.
	Kind Download `json:"kind"`
	// NodeImage is the kind node image, pinned by digest.
	NodeImage string `json:"node_image"`
	// CanaryImage is the agnhost image of the container outside the cluster.
	CanaryImage string `json:"canary_image"`
	// Calico is manifests/calico.yaml and the digest of every image in it.
	Calico struct {
		Download
		// Images maps a repository in the manifest to "sha256:...".
		Images map[string]string `json:"images"`
	} `json:"calico"`
}

// Download is a released file, pinned by checksum.
type Download struct {
	Version string `json:"version"`
	SHA256  string `json:"sha256"`
}

const (
	kindURL   = "https://github.com/kubernetes-sigs/kind/releases/download/%s/kind-linux-amd64"
	calicoURL = "https://raw.githubusercontent.com/projectcalico/calico/%s/manifests/calico.yaml"

	// The ports the canary answers on: HTTP over TCP, and agnhost's UDP
	// protocol.
	canaryTCPPort = "8080"
	canaryUDPPort = "8081"

	podSubnetV4 = "192.168.0.0/16"
	podSubnetV6 = "fd00:10:244::/56"

	// clusterTimeout bounds setting up and testing, diagnoseTimeout printing
	// what explains a failure and clusterCleanupTimeout removing the cluster.
	// Together they stay below the job's 30 minutes.
	clusterTimeout        = 21 * time.Minute
	diagnoseTimeout       = 90 * time.Second
	clusterCleanupTimeout = 4 * time.Minute
	// maxTestTimeout is the most a suite may give go test within
	// clusterTimeout.
	maxTestTimeout = 18 * time.Minute
	// requestTimeout bounds one request while collecting diagnostics.
	requestTimeout = "--request-timeout=15s"

	// After a run was cut short the engine may still finish what it had
	// accepted: cleanup repeats until nothing has appeared for this many
	// rounds, settleInterval apart.
	settleRounds   = 10
	settleInterval = time.Second

	// Bounds of what is printed after a failure.
	logLines      = 150
	logBytes      = 64 << 10
	maxNamespaces = 10
)

var (
	versionPattern = regexp.MustCompile(`^v[0-9]+\.[0-9]+\.[0-9]+$`)
	shaPattern     = regexp.MustCompile(`^[0-9a-f]{64}$`)
	digestPattern  = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	imagePattern   = regexp.MustCompile(`^([ \t]*(?:-[ \t]+)?image:[ \t]+)(\S+)[ \t]*$`)
	// imageKey finds every line that names an image, however it is written.
	imageKey = regexp.MustCompile(`(^|[ \t{,\[-])["']?image["']?[ \t]*:`)
)

// check returns what is wrong with the pins.
func (p *Pins) check() []string {
	if p == nil {
		return []string{"a suite with a cluster needs the top-level \"kind\" pins"}
	}
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, "kind: "+fmt.Sprintf(format, args...)) }
	for name, d := range map[string]Download{"kind": p.Kind, "calico": p.Calico.Download} {
		if !versionPattern.MatchString(d.Version) || !shaPattern.MatchString(d.SHA256) {
			add("%s needs a version such as v1.2.3 and a sha256", name)
		}
	}
	for _, image := range []string{p.NodeImage, p.CanaryImage} {
		if !pinnedPattern.MatchString(image) {
			add("image %q is not pinned by digest (name@sha256:...)", image)
		}
	}
	if len(p.Calico.Images) == 0 {
		add("calico needs the digests of its images")
	}
	for repository, digest := range p.Calico.Images {
		if !digestPattern.MatchString(digest) {
			add("calico image %s needs a digest (sha256:...)", repository)
		}
	}
	return problems
}

// check returns what is wrong with the cluster of a suite.
func (c *Cluster) check() []string {
	var problems []string
	add := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	if len(c.Dataplanes) == 0 {
		add("cluster needs at least one dataplane")
	}
	for i, d := range c.Dataplanes {
		if !slices.Contains([]string{IPTables, NFTables, EBPF}, d) {
			add("unknown dataplane %q (iptables, nftables or ebpf)", d)
		}
		if slices.Contains(c.Dataplanes[:i], d) {
			add("dataplane %q listed twice", d)
		}
	}
	if d, err := time.ParseDuration(c.testTimeout()); err != nil || d < time.Minute || d > maxTestTimeout {
		add("cluster timeout must be a duration from 1m to %s", maxTestTimeout)
	}
	for env, image := range c.Images {
		if !envPattern.MatchString(env) {
			add("%q is not an environment variable name", env)
		}
		if env == "KUBECONFIG" || env == "KIND" || strings.HasPrefix(env, "KIND_") {
			add("%s is set by gox", env)
		}
		if !pinnedPattern.MatchString(image) {
			add("image %q is not pinned by digest (name@sha256:...)", image)
		}
	}
	return problems
}

// cluster is the kind cluster of one run. Everything it creates carries its
// random name.
type cluster struct {
	r         Runner
	pins      *Pins
	spec      *Cluster
	dataplane string
	name      string
	dir       string // kubeconfig, downloads and generated files
	// What has been created or may have been, for cleanup.
	created    bool
	up         bool     // kind made the cluster; there is something to ask
	abandoned  bool     // the run was cut short; the engine may still create
	present    []image  // the host's images before the run
	pulled     []string // the ones the run pulls that were not there
	namespaces []string // the ones of a fresh cluster
}

// image is a row of the engine's image list.
type image struct{ repository, tag, digest string }

// familiar drops what the engine does not show of Docker Hub names.
func familiar(repository string) string {
	return strings.TrimPrefix(strings.TrimPrefix(repository, "docker.io/"), "library/")
}

// has reports whether the list has the image of a reference pinned by digest.
func has(images []image, ref string) bool {
	name, digest, _ := strings.Cut(ref, "@")
	if i := strings.LastIndex(name, ":"); i > strings.LastIndex(name, "/") {
		name = name[:i]
	}
	return slices.ContainsFunc(images, func(i image) bool {
		return familiar(i.repository) == familiar(name) && i.digest == digest
	})
}

func (r Runner) listImages(ctx context.Context) ([]image, error) {
	out, err := r.output(ctx, "docker", "image", "ls", "--all", "--digests", "--format", "{{.Repository}} {{.Tag}} {{.Digest}}")
	if err != nil {
		return nil, fmt.Errorf("list images: %w", err)
	}
	var images []image
	for line := range strings.Lines(out) {
		if f := strings.Fields(line); len(f) == 3 {
			images = append(images, image{f[0], f[1], f[2]})
		}
	}
	return images, nil
}

// env is set for kind and kubectl: a kubeconfig and a Docker network that
// belong to this run.
func (c *cluster) env() []string {
	return []string{
		"KUBECONFIG=" + c.kubeconfig(),
		"KIND_EXPERIMENTAL_PROVIDER=docker",
		"KIND_EXPERIMENTAL_DOCKER_NETWORK=" + c.name,
	}
}

func (c *cluster) kubeconfig() string { return filepath.Join(c.dir, "kubeconfig") }
func (c *cluster) kind() string       { return filepath.Join(c.dir, "kind") }

// run runs a program with the cluster's environment.
func (c *cluster) run(ctx context.Context, args ...string) (string, error) {
	var out, errOut strings.Builder
	err := c.r.Exec(ctx, Command{Dir: c.r.Root, Env: c.env(), Args: args, Stdout: &out, Stderr: &errOut})
	if err != nil {
		return out.String(), fmt.Errorf("%s: %w: %s", strings.Join(args, " "), err, tail(errOut.String(), 20, 4<<10))
	}
	return out.String(), nil
}

func (c *cluster) kubectl(ctx context.Context, args ...string) (string, error) {
	return c.run(ctx, append([]string{"kubectl", "--kubeconfig", c.kubeconfig()}, args...)...)
}

// newCluster checks that this machine can run a kind cluster.
func (r Runner) newCluster(ctx context.Context, s Suite, dataplane string) (*cluster, error) {
	if platform := r.platform(); platform != "linux/amd64" {
		return nil, fmt.Errorf("a cluster suite runs on linux/amd64, not %s", platform)
	}
	out, err := r.output(ctx, "docker", "info", "--format", "{{json .}}")
	if err != nil {
		return nil, fmt.Errorf("docker info: %w", err)
	}
	var info struct {
		SecurityOptions                   []string
		CgroupVersion                     string
		MemoryLimit, PidsLimit, CPUShares bool
	}
	if err := json.Unmarshal([]byte(out), &info); err != nil {
		return nil, fmt.Errorf("docker info: %w", err)
	}
	rootless := slices.ContainsFunc(info.SecurityOptions, func(o string) bool { return strings.Contains(o, "name=rootless") })
	if rootless && (info.CgroupVersion != "2" || !info.MemoryLimit || !info.PidsLimit || !info.CPUShares) {
		return nil, errors.New("kind cannot use this rootless Docker engine: it needs cgroup v2 with the cpu, memory " +
			"and pids controllers delegated (systemd Delegate=yes); use a rootful engine or the integration workflow")
	}
	if _, err := r.output(ctx, "kubectl", "version", "--client"); err != nil {
		return nil, fmt.Errorf("a cluster suite needs kubectl: %w", err)
	}
	present, err := r.listImages(ctx)
	if err != nil {
		return nil, err
	}
	dir, err := os.MkdirTemp("", "gox-kind-")
	if err != nil {
		return nil, fmt.Errorf("temporary directory: %w", err)
	}
	return &cluster{
		r: r, pins: s.Pins, spec: s.Cluster, dataplane: dataplane, dir: dir, present: present,
		name: "gox-it-" + strings.ToLower(rand.Text()[:10]),
	}, nil
}

// download fetches a pinned file into the cluster's directory.
func (c *cluster) download(ctx context.Context, url, want, path string, mode os.FileMode) error {
	data, err := c.r.fetch(ctx, url)
	if err != nil {
		return fmt.Errorf("download %s: %w", url, err)
	}
	sum := sha256.Sum256(data)
	if got := hex.EncodeToString(sum[:]); got != want {
		return fmt.Errorf("%w: %s has sha256 %s, want %s", errChecksum, url, got, want)
	}
	if err := os.WriteFile(path, data, mode); err != nil {
		return fmt.Errorf("write %s: %w", path, err)
	}
	return nil
}

var (
	errChecksum = errors.New("integration: checksum mismatch")
	errManifest = errors.New("integration: unexpected calico.yaml")
	errCanary   = errors.New("integration: the canary has no IPv4 and IPv6 address")
)

// pull pulls an image to the host and remembers it if it is new.
func (c *cluster) pull(ctx context.Context, ref string) error {
	if !has(c.present, ref) {
		c.pulled = append(c.pulled, ref) // also when the pull fails halfway
	}
	if _, err := c.r.output(ctx, "docker", "pull", "--quiet", ref); err != nil {
		return fmt.Errorf("pull %s: %w", ref, err)
	}
	return nil
}

// kindConfig is the cluster: one control plane and two workers, dual-stack.
func kindConfig(dataplane string) string {
	proxy := dataplane
	if dataplane == EBPF {
		proxy = "none" // Calico replaces kube-proxy.
	}
	return `kind: Cluster
apiVersion: kind.x-k8s.io/v1alpha4
networking:
  disableDefaultCNI: true
  ipFamily: dual
  podSubnet: "` + podSubnetV4 + "," + podSubnetV6 + `"
  kubeProxyMode: ` + proxy + `
nodes:
  - role: control-plane
  - role: worker
  - role: worker
`
}

// onWorkers is a patch that keeps a Deployment off the control plane node.
const onWorkers = `{"spec":{"template":{"spec":{"affinity":{"nodeAffinity":{` +
	`"requiredDuringSchedulingIgnoredDuringExecution":{"nodeSelectorTerms":[` +
	`{"matchExpressions":[{"key":"node-role.kubernetes.io/control-plane","operator":"DoesNotExist"}]}]}}}}}}}`

// calicoManifest turns the released manifest into the cluster's: dual-stack,
// defaultEndpointToHostAction Drop, the dataplane, and every image by digest.
func calicoManifest(manifest, dataplane string, images map[string]string) (string, error) {
	const envVar = "            - name: %s\n              value: %q\n"
	env := func(name, value string) string { return fmt.Sprintf(envVar, name, value) }
	extra := []string{
		env("FELIX_IPV6SUPPORT", "true"), env("IP6", "autodetect"), env("CALICO_IPV4POOL_CIDR", podSubnetV4),
		env("CALICO_IPV6POOL_CIDR", podSubnetV6), env("CALICO_IPV6POOL_NAT_OUTGOING", "true"),
	}
	switch dataplane {
	case NFTables:
		extra = append(extra, env("FELIX_NFTABLESMODE", "Enabled"))
	case EBPF:
		extra = append(extra, env("FELIX_BPFENABLED", "true"))
	}
	for _, sub := range [][2]string{
		{env("FELIX_IPV6SUPPORT", "false"), strings.Join(extra, "")},
		{env("FELIX_DEFAULTENDPOINTTOHOSTACTION", "ACCEPT"), env("FELIX_DEFAULTENDPOINTTOHOSTACTION", "DROP")},
		{
			"\"type\": \"calico-ipam\"\n",
			"\"type\": \"calico-ipam\",\n              \"assign_ipv4\": \"true\",\n              \"assign_ipv6\": \"true\"\n",
		},
	} {
		if n := strings.Count(manifest, sub[0]); n != 1 {
			return "", fmt.Errorf("%w: %d of %q, want 1", errManifest, n, strings.TrimSpace(sub[0]))
		}
		manifest = strings.Replace(manifest, sub[0], sub[1], 1)
	}
	var unpinned []string
	used := map[string]bool{}
	lines := strings.Split(manifest, "\n")
	for i, line := range lines {
		if !imageKey.MatchString(line) {
			continue
		}
		m := imagePattern.FindStringSubmatch(line)
		if m == nil {
			unpinned = append(unpinned, strings.TrimSpace(line))
			continue
		}
		repository := m[2]
		if i := strings.LastIndex(repository, ":"); i > strings.LastIndex(repository, "/") {
			repository = repository[:i]
		}
		digest, ok := images[repository]
		if !ok {
			unpinned = append(unpinned, m[2])
			continue
		}
		used[repository] = true
		lines[i] = m[1] + repository + "@" + digest
	}
	manifest = strings.Join(lines, "\n")
	if len(unpinned) > 0 {
		return "", fmt.Errorf("%w: no digest for %s", errManifest, strings.Join(unpinned, ", "))
	}
	for _, repository := range slices.Sorted(maps.Keys(images)) {
		if !used[repository] {
			return "", fmt.Errorf("%w: it has no image %s", errManifest, repository)
		}
	}
	return manifest, nil
}

// start creates the cluster and the canary and returns the environment of the
// tests.
func (c *cluster) start(ctx context.Context) ([]string, error) {
	calico := filepath.Join(c.dir, "calico.yaml")
	if err := c.download(ctx, fmt.Sprintf(kindURL, c.pins.Kind.Version), c.pins.Kind.SHA256, c.kind(), 0o700); err != nil {
		return nil, err
	}
	err := c.download(ctx, fmt.Sprintf(calicoURL, c.pins.Calico.Version), c.pins.Calico.SHA256, calico, 0o600)
	if err != nil {
		return nil, err
	}
	released, err := os.ReadFile(calico)
	if err != nil {
		return nil, fmt.Errorf("read calico.yaml: %w", err)
	}
	manifest, err := calicoManifest(string(released), c.dataplane, c.pins.Calico.Images)
	if err != nil {
		return nil, err
	}
	config := filepath.Join(c.dir, "kind.yaml")
	for path, content := range map[string]string{calico: manifest, config: kindConfig(c.dataplane)} {
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			return nil, fmt.Errorf("write %s: %w", path, err)
		}
	}
	for _, image := range []string{c.pins.NodeImage, c.pins.CanaryImage} {
		if err := c.pull(ctx, image); err != nil {
			return nil, err
		}
	}

	c.progress("creating cluster %s (%s)", c.name, c.dataplane)
	c.created = true
	_, err = c.run(ctx, c.kind(), "create", "cluster", "--name", c.name, "--image", c.pins.NodeImage,
		"--config", config, "--kubeconfig", c.kubeconfig())
	if err != nil {
		return nil, err
	}
	c.up = true
	steps := [][]string{{"apply", "-f", calico}}
	if c.dataplane == EBPF {
		// Without kube-proxy, Calico must be told where the API server is.
		steps = [][]string{{
			"create", "configmap", "-n", "kube-system", "kubernetes-services-endpoint",
			"--from-literal=KUBERNETES_SERVICE_HOST=" + c.name + "-control-plane",
			"--from-literal=KUBERNETES_SERVICE_PORT=6443",
		}, {"apply", "-f", calico}}
	}
	steps = append(steps,
		[]string{"-n", "kube-system", "rollout", "status", "daemonset/calico-node", "--timeout=400s"},
		[]string{"wait", "--for=condition=Ready", "nodes", "--all", "--timeout=200s"},
	)
	// With defaultEndpointToHostAction Drop, a Pod on the control plane node
	// does not reach the API server of that node, whatever the dataplane, and
	// these two never get ready there. The workers are ready by now, so they
	// move there before their rollouts are waited for. The rolling update keeps
	// an old Pod until its new one is ready, so the old one serves meanwhile.
	for _, name := range []string{"coredns", "calico-kube-controllers"} {
		steps = append(steps, []string{"-n", "kube-system", "patch", "deployment", name, "--type=merge", "-p", onWorkers})
	}
	steps = append(steps,
		[]string{"-n", "kube-system", "rollout", "status", "deployment/calico-kube-controllers", "--timeout=200s"},
		[]string{"-n", "kube-system", "rollout", "status", "deployment/coredns", "--timeout=200s"},
	)
	for _, step := range steps {
		if _, err := c.kubectl(ctx, step...); err != nil {
			return nil, err
		}
	}
	if c.namespaces, err = c.listNamespaces(ctx); err != nil {
		return nil, err
	}

	env := []string{
		"KUBECONFIG=" + c.kubeconfig(),
		"KIND=" + c.kind(),
		"KIND_CLUSTER=" + c.name,
		"KIND_DATAPLANE=" + c.dataplane,
	}
	canary, err := c.startCanary(ctx)
	if err != nil {
		return nil, err
	}
	env = append(env, canary...)
	images, err := c.load(ctx)
	if err != nil {
		return nil, err
	}
	return append(env, images...), nil
}

// startCanary starts the container outside the cluster, on its network.
func (c *cluster) startCanary(ctx context.Context) ([]string, error) {
	name := c.name + "-canary"
	_, err := c.r.output(ctx, "docker", "run", "--detach", "--name", name, "--network", c.name, c.pins.CanaryImage,
		"netexec", "--http-port="+canaryTCPPort, "--udp-port="+canaryUDPPort)
	if err != nil {
		return nil, fmt.Errorf("start the canary: %w", err)
	}
	out, err := c.r.output(ctx, "docker", "inspect", "--format",
		"{{range .NetworkSettings.Networks}}{{.IPAddress}} {{.GlobalIPv6Address}}{{end}}", name)
	if err != nil {
		return nil, fmt.Errorf("inspect the canary: %w", err)
	}
	addrs := strings.Fields(out)
	if len(addrs) != 2 {
		return nil, fmt.Errorf("%w: %q", errCanary, strings.TrimSpace(out))
	}
	return []string{
		"KIND_CANARY_IPV4=" + addrs[0], "KIND_CANARY_IPV6=" + addrs[1],
		"KIND_CANARY_TCP_PORT=" + canaryTCPPort, "KIND_CANARY_UDP_PORT=" + canaryUDPPort,
	}, nil
}

// load has every node pull the images of the suite, so that they stay off the
// host and go away with the nodes.
func (c *cluster) load(ctx context.Context) ([]string, error) {
	if len(c.spec.Images) == 0 {
		return nil, nil
	}
	nodes, err := c.run(ctx, c.kind(), "get", "nodes", "--name", c.name)
	if err != nil {
		return nil, err
	}
	var env []string
	for _, key := range slices.Sorted(maps.Keys(c.spec.Images)) {
		image := c.spec.Images[key]
		for node := range strings.FieldsSeq(nodes) {
			if _, err := c.r.output(ctx, "docker", "exec", node, "crictl", "pull", image); err != nil {
				return nil, fmt.Errorf("pull %s on %s: %w", image, node, err)
			}
		}
		env = append(env, key+"="+image)
	}
	return env, nil
}

func (c *cluster) listNamespaces(ctx context.Context) ([]string, error) {
	out, err := c.kubectl(ctx, "get", "namespaces", "-o", "jsonpath={.items[*].metadata.name}")
	return strings.Fields(out), err
}

// diagnose prints, bounded, what explains a failure: the Pods, Calico's logs
// and the events of the namespaces the tests created.
func (c *cluster) diagnose(ctx context.Context, w io.Writer) {
	if !c.up {
		return
	}
	section := func(title string, args ...string) {
		out, err := c.kubectl(ctx, append(args, requestTimeout)...)
		if err != nil {
			out += err.Error()
		}
		fmt.Fprintf(w, "\n--- %s\n%s\n", title, tail(out, logLines, logBytes))
	}
	section("pods", "get", "pods", "--all-namespaces", "-o", "wide")
	pods, err := c.kubectl(ctx, "-n", "kube-system", "get", "pods", "-l", "k8s-app in (calico-node, calico-kube-controllers)",
		"-o", "jsonpath={.items[*].metadata.name}", requestTimeout)
	if err != nil {
		fmt.Fprintf(w, "list Calico's pods: %v\n", err)
	}
	for pod := range strings.FieldsSeq(pods) {
		section("logs of "+pod, "-n", "kube-system", "logs", pod, fmt.Sprintf("--tail=%d", logLines))
	}
	namespaces, err := c.listNamespaces(ctx)
	if err != nil {
		fmt.Fprintf(w, "list namespaces: %v\n", err)
	}
	namespaces = slices.DeleteFunc(namespaces, func(n string) bool { return n != "default" && slices.Contains(c.namespaces, n) })
	for _, ns := range namespaces[:min(len(namespaces), maxNamespaces)] {
		section("events in "+ns, "-n", ns, "get", "events", "--sort-by=.lastTimestamp")
	}
}

// remove deletes what the run created and returns what could not be deleted.
func (c *cluster) remove(ctx context.Context) []string {
	var problems []string
	fail := func(format string, args ...any) { problems = append(problems, fmt.Sprintf(format, args...)) }
	if c.created {
		if _, err := c.run(ctx, c.kind(), "delete", "cluster", "--name", c.name, "--kubeconfig", c.kubeconfig()); err != nil {
			fail("delete the cluster: %v", err)
		}
	}
	// The canary, the network kind leaves behind and the images.
	if _, err := c.sweep(ctx); err != nil {
		fail("%v", err)
	}
	if c.abandoned {
		if err := c.settle(ctx); err != nil {
			fail("remove what appeared late: %v", err)
		}
	}
	if err := os.RemoveAll(c.dir); err != nil {
		fail("remove %s: %v", c.dir, err)
	}
	return problems
}

// settle sweeps until nothing of the run has appeared for a while: the engine
// finishes a request it has accepted also when the client was killed.
func (c *cluster) settle(ctx context.Context) error {
	for quiet := 0; quiet < settleRounds; quiet++ {
		select {
		case <-ctx.Done():
			return fmt.Errorf("still appearing: %w", ctx.Err())
		case <-time.After(settleInterval):
		}
		found, err := c.sweep(ctx)
		if err != nil {
			return err
		}
		if found {
			quiet = -1
		}
	}
	return nil
}

// sweep removes the containers and the network that carry the run's name, the
// images the run pulled and those tagged with its name. found reports whether
// there was anything.
func (c *cluster) sweep(ctx context.Context) (found bool, err error) {
	var errs []error
	remove := func(args ...string) {
		found = true
		if _, err := c.r.output(ctx, args...); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", strings.Join(args, " "), err))
		}
	}
	list := func(args ...string) []string {
		out, err := c.r.output(ctx, args...)
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", strings.Join(args, " "), err))
		}
		return strings.Fields(out)
	}
	if ids := list("docker", "ps", "--all", "--quiet", "--no-trunc", "--filter", "name=^"+c.name+"-"); len(ids) > 0 {
		remove(append([]string{"docker", "rm", "--force", "--volumes"}, ids...)...)
	}
	if len(list("docker", "network", "ls", "--quiet", "--filter", "name=^"+c.name+"$")) > 0 {
		remove("docker", "network", "rm", c.name)
	}
	images, err := c.r.listImages(ctx)
	if err != nil {
		errs = append(errs, err)
	}
	for _, ref := range c.pulled {
		if has(images, ref) {
			remove("docker", "image", "rm", ref)
		}
	}
	for _, i := range images {
		if i.tag == c.name {
			remove("docker", "image", "rm", i.repository+":"+i.tag)
		}
	}
	return found, errors.Join(errs...)
}

func (c *cluster) progress(format string, args ...any) {
	fmt.Fprintf(c.r.Out, format+"\n", args...)
}

// tail returns the last lines of s, at most size bytes.
func tail(s string, lines, size int) string {
	all := strings.Split(strings.TrimRight(s, "\n"), "\n")
	s = strings.Join(all[max(len(all)-lines, 0):], "\n")
	return s[max(len(s)-size, 0):]
}
