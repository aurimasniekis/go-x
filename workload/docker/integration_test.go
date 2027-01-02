//go:build integration && linux && (amd64 || arm64)

// The tests of this file run against a real Docker Engine, reached through a
// TCP endpoint: a proxy in front of the engine's socket, which is also how
// failures of the engine are injected. No test shares a path with the engine's
// host. The gateway is a small one in this process.
//
// They are opt-in: go test -tags integration -run TestIntegration ./...
// DOCKER_HOST selects the engine. The containers must reach one address of
// this host; GOX_DOCKER_GATEWAY_IP overrides which.
package docker_test

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/network/relay"
	// The helper binary is built from this module's requirements.
	_ "github.com/aurimasniekis/go-x/pki/trust"
	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/docker"
	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/isolationtest"
)

const (
	alpineImage = "alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e"
	toolsImage  = "buildpack-deps:bookworm-scm@sha256:f72a59dae9cb6862c944362ab93ec2d99cda8d2b8dbbabfb4b0b8a2ae832ebae"
	labelPrefix = "com.github.aurimasniekis.go-x.docker."
	apiPath     = "/v1.48"
)

func imageFrom(variable, fallback string) string {
	if v := os.Getenv(variable); v != "" {
		return v
	}
	return fallback
}

// engineProxy is the TCP endpoint in front of the engine.
type engineProxy struct {
	server *httptest.Server

	mu      sync.Mutex
	fail    map[*regexp.Regexp]bool
	cut     chan struct{} // closed while the engine is cut off
	down    bool
	names   map[string]string // container ID to name
	labels  map[string]map[string]string
	started map[string]bool // "id/generation" of workloads that had a process
}

func engineTarget(t *testing.T) (network, address string) {
	t.Helper()
	host := os.Getenv("DOCKER_HOST")
	if host == "" {
		return "unix", "/var/run/docker.sock"
	}
	u, err := url.Parse(host)
	if err != nil {
		t.Fatal(err)
	}
	if u.Scheme == "unix" {
		return "unix", u.Path
	}
	return "tcp", u.Host
}

func newProxy(t *testing.T, network, address string) *engineProxy {
	t.Helper()
	p := &engineProxy{
		fail: map[*regexp.Regexp]bool{}, cut: make(chan struct{}), names: map[string]string{},
		labels: map[string]map[string]string{}, started: map[string]bool{},
	}
	rp := &httputil.ReverseProxy{
		Rewrite: func(r *httputil.ProxyRequest) { r.Out.URL.Scheme, r.Out.URL.Host = "http", "engine" },
		Transport: &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, address)
		}},
		FlushInterval:  -1,
		ErrorHandler:   func(http.ResponseWriter, *http.Request, error) { panic(http.ErrAbortHandler) },
		ModifyResponse: p.record,
	}
	p.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := r.Method + " " + strings.TrimPrefix(r.URL.Path, apiPath)
		if name := r.URL.Query().Get("name"); name != "" {
			call += "?" + name[strings.LastIndex(name, "-")+1:]
		}
		p.mu.Lock()
		cut, down, injected := p.cut, p.down, false
		for re := range p.fail {
			injected = injected || re.MatchString(call)
		}
		p.mu.Unlock()
		if down {
			panic(http.ErrAbortHandler)
		}
		if injected {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = io.WriteString(w, `{"message":"injected failure"}`)
			return
		}
		ctx, cancel := context.WithCancel(r.Context())
		defer cancel()
		done := ctx.Done() // ctx is replaced below
		go func() {
			select {
			case <-cut:
				cancel()
			case <-done:
			}
		}()
		if r.Method == http.MethodPost && r.URL.Path == apiPath+"/containers/create" {
			body, _ := io.ReadAll(r.Body)
			var spec struct{ Labels map[string]string }
			_ = json.Unmarshal(body, &spec)
			r.Body = io.NopCloser(bytes.NewReader(body))
			ctx = context.WithValue(ctx, createdKey{}, created{r.URL.Query().Get("name"), spec.Labels})
		}
		// The engine can answer while the transport still looks for the end of
		// the request body. Without full duplex the server closes that body as
		// the answer begins, which fails the send and loses the answer, as seen
		// with the start of an exec.
		if err := http.NewResponseController(w).EnableFullDuplex(); err != nil {
			panic(err)
		}
		rp.ServeHTTP(w, r.WithContext(ctx))
	}))
	t.Cleanup(func() {
		p.disconnect(true)
		p.server.Close()
	})
	return p
}

type createdKey struct{}

type created struct {
	name   string
	labels map[string]string
}

// record remembers which workloads had a process.
func (p *engineProxy) record(res *http.Response) error {
	r := res.Request
	if c, ok := r.Context().Value(createdKey{}).(created); ok && res.StatusCode == http.StatusCreated {
		body, err := io.ReadAll(res.Body)
		if err != nil {
			return err
		}
		res.Body = io.NopCloser(bytes.NewReader(body))
		var out struct{ Id string }
		_ = json.Unmarshal(body, &out)
		p.mu.Lock()
		p.names[out.Id], p.labels[out.Id] = c.name, c.labels
		p.mu.Unlock()
		return nil
	}
	if id, ok := strings.CutSuffix(r.URL.Path, "/start"); ok && res.StatusCode < http.StatusBadRequest {
		id = id[strings.LastIndex(id, "/")+1:]
		p.mu.Lock()
		if strings.HasSuffix(p.names[id], "-workload") {
			p.started[p.labels[id][labelPrefix+"id"]+"/"+p.labels[id][labelPrefix+"generation"]] = true
		}
		p.mu.Unlock()
	}
	return nil
}

func (p *engineProxy) failOn(pattern string) func() {
	re := regexp.MustCompile(pattern)
	p.mu.Lock()
	defer p.mu.Unlock()
	p.fail[re] = true
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		delete(p.fail, re)
	}
}

// disconnect cuts the engine off, or brings it back.
func (p *engineProxy) disconnect(down bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if down && !p.down {
		close(p.cut)
	}
	if !down && p.down {
		p.cut = make(chan struct{})
	}
	p.down = down
}

// call is the tests' own use of the API, past the injected failures.
func (p *engineProxy) call(t *testing.T, method, path string, query url.Values, body, out any) int {
	t.Helper()
	status, err := request(p.server.URL, method, path, query, body, out)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	return status
}

func request(base, method, path string, query url.Values, body, out any) (int, error) {
	var reader io.Reader
	contentType := "application/json"
	switch b := body.(type) {
	case nil:
	case []byte:
		reader, contentType = bytes.NewReader(b), "application/x-tar"
	default:
		content, err := json.Marshal(b)
		if err != nil {
			return 0, err
		}
		reader = bytes.NewReader(content)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	r, err := http.NewRequestWithContext(ctx, method, base+apiPath+path+"?"+query.Encode(), reader)
	if err != nil {
		return 0, err
	}
	r.Header.Set("Content-Type", contentType)
	res, err := http.DefaultClient.Do(r)
	if err != nil {
		return 0, err
	}
	defer func() { _ = res.Body.Close() }()
	content, err := io.ReadAll(io.LimitReader(res.Body, 16<<20))
	if err != nil {
		return res.StatusCode, err
	}
	switch o := out.(type) {
	case nil:
	case *[]byte:
		*o = content
	default:
		if res.StatusCode < http.StatusBadRequest {
			return res.StatusCode, json.Unmarshal(content, o)
		}
	}
	return res.StatusCode, nil
}

// env is one test's engine, gateway and platform.
// alpine is the image of that engine that the containers of the tests run.
type env struct {
	proxy    *engineProxy
	gateway  *gateway
	binaries bootstrap.BinaryProvider
	prefix   string
	alpine   string
	arch     string
	rootless bool
	hostIP   netip.Addr      // an address of this host that containers reach
	bridgeIP netip.Addr      // the gateway of the default network
	opts     []docker.Option // of every platform on it
	socket   bool            // the platforms have WithSocketRelay
}

// newSocketEnv is newEnv for platforms with WithSocketRelay, whose launches
// have the zero Profile.
func newSocketEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	e.useSocketRelay()
	return e
}

func (e *env) useSocketRelay() {
	e.socket, e.opts = true, append(slices.Clone(e.opts), docker.WithSocketRelay())
}

// profile is what a launch of a workload with a gateway has to waive: nothing
// with WithSocketRelay.
func (e *env) profile() isolation.Profile {
	if e.socket {
		return isolation.Profile{}
	}
	return allowed()
}

var envCount atomic.Int32

func newPrefix() string { return fmt.Sprintf("goxit%d-%d", os.Getpid(), envCount.Add(1)) }

func newEnv(t *testing.T) *env {
	t.Helper()
	network, address := engineTarget(t)
	e := &env{proxy: newProxy(t, network, address), prefix: newPrefix(), alpine: imageFrom("DOCKER_ALPINE_IMAGE", alpineImage)}
	e.connect(t, netip.Addr{})
	return e
}

// connect learns the engine and starts a gateway that its containers reach, at
// gatewayIP when it is given.
func (e *env) connect(t *testing.T, gatewayIP netip.Addr) {
	t.Helper()
	var info struct {
		Architecture    string
		SecurityOptions []string
	}
	if status := e.proxy.call(t, http.MethodGet, "/info", nil, nil, &info); status != http.StatusOK {
		t.Fatalf("no engine: status %d", status)
	}
	e.arch = map[string]string{"x86_64": "amd64", "aarch64": "arm64"}[info.Architecture]
	e.rootless = strings.Contains(strings.Join(info.SecurityOptions, " "), "name=rootless")
	var bridge struct {
		IPAM struct{ Config []struct{ Gateway string } }
	}
	e.proxy.call(t, http.MethodGet, "/networks/bridge", nil, nil, &bridge)
	for _, c := range bridge.IPAM.Config {
		if a, err := netip.ParseAddr(c.Gateway); err == nil && a.Is4() {
			e.bridgeIP = a
		}
	}
	e.hostIP = e.bridgeIP
	switch v := os.Getenv("GOX_DOCKER_GATEWAY_IP"); {
	case gatewayIP.IsValid():
		e.hostIP = gatewayIP
	case v != "":
		e.hostIP = netip.MustParseAddr(v)
	case e.rootless:
		// The bridge of a rootless engine is not on the host.
		e.hostIP = hostAddress(t)
	}
	e.gateway = newGateway(t, e.hostIP)
	e.binaries = helper(t, e.arch)
	t.Cleanup(func() { e.cleanup(t) })
}

func hostAddress(t *testing.T) netip.Addr {
	t.Helper()
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range interfaces {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 ||
			strings.HasPrefix(i.Name, "docker") || strings.HasPrefix(i.Name, "br-") || strings.HasPrefix(i.Name, "veth") {
			continue
		}
		addresses, _ := i.Addrs()
		for _, a := range addresses {
			if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Is4() && p.Addr().IsGlobalUnicast() {
				return p.Addr()
			}
		}
	}
	t.Fatal("no address for the containers to reach")
	return netip.Addr{}
}

// cleanup fails the test when a platform left something, and removes it, and
// the images that the test made.
func (e *env) cleanup(t *testing.T) {
	t.Helper()
	e.proxy.disconnect(false)
	for _, o := range e.objects(t) {
		t.Errorf("left on the engine: %s %s", o.kind, o.Name)
		e.remove(t, o.kind, o.ref)
	}
	var images []struct {
		Id       string
		RepoTags []string
	}
	e.proxy.call(t, http.MethodGet, "/images/json", nil, nil, &images)
	for _, i := range images {
		for _, tag := range i.RepoTags {
			if strings.HasPrefix(tag, e.prefix+"-") {
				e.proxy.call(t, http.MethodDelete, "/images/"+tag, nil, nil, nil)
			}
		}
	}
}

func (e *env) remove(t *testing.T, kind, ref string) {
	t.Helper()
	e.proxy.call(t, http.MethodDelete, "/"+kind+"s/"+ref, url.Values{"force": {"1"}, "v": {"1"}}, nil, nil)
}

type object struct {
	isolationtest.Object
	kind, ref string
}

// objects lists what carries the platform's prefix.
func (e *env) objects(t *testing.T) []object {
	t.Helper()
	filters, _ := json.Marshal(map[string][]string{"label": {labelPrefix + "owner=" + e.prefix}})
	query := url.Values{"all": {"1"}, "filters": {string(filters)}}
	var all []object
	add := func(kind, ref, name string, labels map[string]string) {
		generation, _ := strconv.ParseInt(labels[labelPrefix+"generation"], 10, 64)
		all = append(all, object{
			Object: isolationtest.Object{Name: name, ID: labels[labelPrefix+"id"], Generation: generation},
			kind:   kind, ref: ref,
		})
	}
	var containers []struct {
		Id     string
		Names  []string
		Labels map[string]string
	}
	e.proxy.call(t, http.MethodGet, "/containers/json", query, nil, &containers)
	for _, c := range containers {
		add("container", c.Id, strings.TrimPrefix(c.Names[0], "/"), c.Labels)
	}
	var networks []struct {
		Id, Name string
		Labels   map[string]string
	}
	e.proxy.call(t, http.MethodGet, "/networks", query, nil, &networks)
	for _, n := range networks {
		add("network", n.Id, n.Name, n.Labels)
	}
	var volumes struct {
		Volumes []struct {
			Name   string
			Labels map[string]string
		}
	}
	e.proxy.call(t, http.MethodGet, "/volumes", query, nil, &volumes)
	for _, v := range volumes.Volumes {
		add("volume", v.Name, v.Name, v.Labels)
	}
	return all
}

func (e *env) platform(t *testing.T, opts ...docker.Option) *docker.Platform {
	t.Helper()
	opts = append(slices.Concat([]docker.Option{docker.WithNamePrefix(e.prefix), docker.WithPreflightTTL(time.Hour)},
		e.opts), opts...)
	p, err := docker.New(docker.Engine{URL: e.proxy.server.URL}, e.gateway.config(), e.binaries, opts...)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func (e *env) launch(id, image string, command ...string) isolation.Launch {
	return isolation.Launch{
		ID: id, Generation: 1, Image: image, Command: command, DNS: true,
		GatewayToken: func(context.Context) (string, time.Time, error) { return e.gateway.token, time.Time{}, nil },
		Profile:      e.profile(),
	}
}

// allowed waives what the platform never shows: it does not read the setting of
// the engine's host that network.no_host rests on.
func allowed() isolation.Profile {
	return isolation.Profile{Waive: map[isolation.Guarantee]string{isolation.NoHost: "the host is not read"}}
}

// run prepares, starts and waits for a workload and returns what it wrote.
func run(t *testing.T, p *docker.Platform, l isolation.Launch) (int, string) {
	t.Helper()
	code, out, err := attempt(t.Context(), p, l)
	if err != nil {
		t.Fatal(err)
	}
	return code, out
}

// attempt is run for a goroutine other than that of the test.
func attempt(ctx context.Context, p *docker.Platform, l isolation.Launch) (code int, out string, err error) {
	ctx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()
	in, err := p.Prepare(ctx, l)
	if err != nil {
		return 0, "", err
	}
	defer func() { err = errors.Join(err, in.Close(context.WithoutCancel(ctx))) }()
	if err := in.Start(ctx); err != nil {
		return 0, "", err
	}
	if code, err = in.Wait(ctx); err != nil {
		return 0, "", err
	}
	var logs bytes.Buffer
	err = in.Logs(ctx, &logs, &logs)
	return code, logs.String(), err
}

var builds sync.Map // architecture to func() ([]byte, error)

// helper builds the helper binary from the module that this one requires.
func helper(t *testing.T, arch string) bootstrap.BinaryProvider {
	t.Helper()
	build, _ := builds.LoadOrStore(arch, sync.OnceValues(func() ([]byte, error) {
		return goBuild(arch, "build", "-trimpath", "github.com/aurimasniekis/go-x/workload/bootstrap/cmd/bootstrap")
	}))
	content, err := build.(func() ([]byte, error))()
	if err != nil {
		t.Fatal(err)
	}
	provider, err := bootstrap.FromBytes(bootstrap.Target{OS: "linux", Arch: arch}, content)
	if err != nil {
		t.Fatal(err)
	}
	return provider
}

func goBuild(arch string, args ...string) ([]byte, error) { return goBuildIn("", arch, args...) }

// goBuildIn builds in a directory; empty is the package's.
func goBuildIn(source, arch string, args ...string) ([]byte, error) {
	dir, err := os.MkdirTemp("", "goxit")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(dir) }()
	out := filepath.Join(dir, "binary")
	args = append([]string{args[0], "-o", out}, args[1:]...)
	cmd := exec.CommandContext(context.Background(), "go", args...)
	cmd.Dir = source
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0")
	if source != "" {
		cmd.Env = append(cmd.Env, "GOWORK=off")
	}
	if output, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("go %s: %w: %s", strings.Join(args, " "), err, output)
	}
	return os.ReadFile(out)
}

// gateway is a relay listener with an HTTP proxy to one allowed upstream and a
// resolver that answers every allowed name with the address the query arrived
// at.
type gateway struct {
	address netip.AddrPort
	roots   []byte
	token   string

	upstream, forbidden *upstream

	mu    sync.Mutex
	names map[string]int // what was asked of the resolver
}

func (g *gateway) asked(name string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.names[name]
}

type upstream struct {
	server *httptest.Server
	mu     sync.Mutex
	hits   map[string]int
	cut    atomic.Int32 // streams that the client gave up
}

func (u *upstream) total() (n int) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, hits := range u.hits {
		n += hits
	}
	return n
}

func (u *upstream) count(path string) int {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.hits[path]
}

func newUpstream(t *testing.T) *upstream {
	t.Helper()
	u := &upstream{hits: map[string]int{}}
	u.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		u.mu.Lock()
		u.hits[r.URL.Path]++
		u.mu.Unlock()
		w.Header().Set("Content-Type", "text/plain")
		switch r.URL.Path {
		case "/stream":
			u.stream(w, r)
		case "/flood":
			flood(w)
		case "/repo.git/info/refs":
			_, _ = io.WriteString(w, strings.Repeat("a1", 20)+"\trefs/heads/main\n")
		case "/repo.git/HEAD":
			_, _ = io.WriteString(w, "ref: refs/heads/main\n")
		default:
			_, _ = io.WriteString(w, "reached "+r.URL.Path+"\n")
		}
	}))
	t.Cleanup(u.server.Close)
	return u
}

// stream sends lines until the client is gone, and at most two minutes.
func (u *upstream) stream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		return
	}
	end := time.After(2 * time.Minute)
	for {
		if _, err := io.WriteString(w, "line\n"); err != nil {
			u.cut.Add(1)
			return
		}
		flusher.Flush()
		select {
		case <-r.Context().Done():
			u.cut.Add(1)
			return
		case <-end:
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// flood writes as fast as the client reads, until it is gone, and at most a
// minute.
func flood(w http.ResponseWriter) {
	if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Minute)); err != nil {
		return
	}
	chunk := make([]byte, 64<<10)
	for {
		if _, err := w.Write(chunk); err != nil {
			return
		}
	}
}

// allowedHost is the one name the gateway forwards.
const allowedHost = "upstream.test"

func newGateway(t *testing.T, ip netip.Addr) *gateway {
	t.Helper()
	certificate, roots := serverCertificate(t, "gateway.test")
	random := make([]byte, 16)
	_, _ = rand.Read(random)
	g := &gateway{
		roots: roots, token: fmt.Sprintf("it-%x", random), upstream: newUpstream(t), forbidden: newUpstream(t),
		names: map[string]int{},
	}
	raw, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", net.JoinHostPort(ip.String(), "0"))
	if err != nil {
		t.Fatal(err)
	}
	g.address = netip.MustParseAddrPort(raw.Addr().String())
	listener, err := relay.NewListener(raw, &tls.Config{MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{certificate}})
	if err != nil {
		t.Fatal(err)
	}
	target, err := url.Parse(g.upstream.server.URL)
	if err != nil {
		t.Fatal(err)
	}
	forward := httputil.NewSingleHostReverseProxy(target)
	server := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Host != allowedHost {
				http.Error(w, "forbidden by the gateway", http.StatusForbidden)
				return
			}
			forward.ServeHTTP(w, r)
		}),
		ConnState: func(c net.Conn, s http.ConnState) {
			// A stream with another token is refused before it is read.
			if rc, ok := c.(*relay.Conn); ok && s == http.StateNew && rc.Token() != g.token {
				_ = rc.Close()
			}
		},
	}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Go(func() { _ = listener.Serve(ctx) })
	wg.Go(func() { _ = server.Serve(listener.Service(relay.TCP)) })
	wg.Go(func() {
		dns := listener.Service(relay.DNS)
		for {
			c, err := dns.Accept()
			if err != nil {
				return
			}
			go g.resolve(c)
		}
	})
	t.Cleanup(func() {
		cancel()
		_ = server.Close()
		wg.Wait()
	})
	return g
}

func (g *gateway) config() docker.Gateway {
	return docker.Gateway{Address: g.address, ServerName: "gateway.test", RootsPEM: g.roots}
}

// resolve answers the queries of one stream.
func (g *gateway) resolve(c net.Conn) {
	defer func() { _ = c.Close() }()
	rc, ok := c.(*relay.Conn)
	if !ok || rc.Token() != g.token {
		return
	}
	_ = c.SetDeadline(time.Now().Add(time.Minute))
	arrival, err := netip.ParseAddrPort(c.LocalAddr().String())
	if err != nil {
		return
	}
	r := bufio.NewReader(c)
	for {
		var size uint16
		if binary.Read(r, binary.BigEndian, &size) != nil {
			return
		}
		query := make([]byte, size)
		if _, err := io.ReadFull(r, query); err != nil {
			return
		}
		answer, name := answerDNS(query, arrival.Addr())
		if answer == nil {
			return
		}
		g.mu.Lock()
		g.names[name]++
		g.mu.Unlock()
		if _, err := c.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(answer))), answer...)); err != nil {
			return
		}
	}
}

// answerDNS answers a query for allowed.test names with the address, and every
// other name as not existing.
func answerDNS(query []byte, address netip.Addr) ([]byte, string) {
	if len(query) < 17 {
		return nil, ""
	}
	var labels []string
	i := 12
	for i < len(query) && query[i] != 0 {
		n := int(query[i])
		if i+1+n > len(query) {
			return nil, ""
		}
		labels = append(labels, string(query[i+1:i+1+n]))
		i += 1 + n
	}
	end := i + 5
	if end > len(query) {
		return nil, ""
	}
	known := strings.EqualFold(strings.Join(labels, "."), allowedHost) ||
		strings.EqualFold(strings.Join(labels, "."), "forbidden.test")
	isA := binary.BigEndian.Uint16(query[i+1:]) == 1
	answer := append([]byte{}, query[:end]...)
	flags := uint16(0x8180)
	if !known {
		flags |= 3
	}
	binary.BigEndian.PutUint16(answer[2:], flags)
	binary.BigEndian.PutUint16(answer[4:], 1)
	clear(answer[6:12])
	if known && isA {
		binary.BigEndian.PutUint16(answer[6:], 1)
		four := address.As4()
		answer = append(answer, 0xc0, 12, 0, 1, 0, 1, 0, 0, 0, 5, 0, 4)
		answer = append(answer, four[:]...)
	}
	return answer, strings.ToLower(strings.Join(labels, "."))
}

func serverCertificate(t *testing.T, name string) (tls.Certificate, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	authority := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "test authority"},
		NotBefore: now.Add(-time.Hour), NotAfter: now.Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	authorityDER, err := x509.CreateCertificate(rand.Reader, authority, authority, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: authority.NotBefore, NotAfter: authority.NotAfter,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	leafDER, err := x509.CreateCertificate(rand.Reader, leaf, authority, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{leafDER}, PrivateKey: key},
		pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: authorityDER})
}

func TestIntegrationPreflight(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	e.record(t)
	preflight(t, e)
}

func preflight(t *testing.T, e *env) {
	t.Helper()
	p := e.platform(t)
	report, err := p.Validate(t.Context(), e.profile())
	for _, f := range report.Findings {
		t.Log(f.Guarantee, f.Level, f.Evidence, f.Probes, f.Detail)
		switch f.Guarantee {
		case isolation.NoHost:
			// It is enforced only where the workload has no interface.
			if (f.Level == isolation.Enforced) != e.socket || !slices.Contains(f.Probes, "bound_udp") {
				t.Error("no_host is enforced or not, or no bound socket was tried:", f.Level)
			}
		case isolation.NoVsock:
			// The control made a socket without a filter, and the workload
			// could by no way.
			if f.Level != isolation.Enforced || !slices.Contains(f.Probes, "vsock_any") {
				t.Error("no_vsock is not shown by a probe of every way")
			}
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Log("platform:", report.Platform, report.Support)
	if _, err := p.Validate(t.Context(), isolation.Profile{}); (err == nil) != e.socket {
		t.Error("a profile without a waiver:", err)
	}
}

// record logs what the matrix of the README needs of this engine.
func (e *env) record(t *testing.T) {
	t.Helper()
	var version struct{ Version, Arch, KernelVersion string }
	e.proxy.call(t, http.MethodGet, "/version", nil, nil, &version)
	var info struct {
		SecurityOptions        []string
		CgroupDriver           string
		PidsLimit, MemoryLimit bool
	}
	e.proxy.call(t, http.MethodGet, "/info", nil, nil, &info)
	t.Logf("engine %s %s, kernel %s, %v, cgroups %s, limits: processes %t, memory %t",
		version.Version, version.Arch, version.KernelVersion, info.SecurityOptions, info.CgroupDriver,
		info.PidsLimit, info.MemoryLimit)
	t.Logf("rp_filter of the engine's host, all and default: %s", strings.Join(strings.Fields(
		e.output(t, "host", "cat", "/proc/sys/net/ipv4/conf/all/rp_filter", "/proc/sys/net/ipv4/conf/default/rp_filter")), " "))
}

// IPv6 has no rp_filter, and the engine's host may have it on its side of a
// workload's network. The workload has none on its interface, also not the
// link-local address that a datagram to every node of the link needs.
func TestIntegrationNoIPv6(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	const everyNode = "[ff02::1%eth0]:9000"
	l := e.attackLaunch(t, "no-ipv6", "bound", []string{everyNode})
	code, out := run(t, e.platform(t), l)
	t.Log("exit code", code, out)
	if !strings.Contains(out, "DENIED bound "+everyNode) && !strings.Contains(out, "FAILED bound "+everyNode) {
		t.Error("a datagram to every node of the link was sent")
	}
	l = e.launch("no-ipv6-address", e.alpine, "sh", "-c",
		"cat /proc/sys/net/ipv6/conf/eth0/disable_ipv6; grep -c eth0 /proc/net/if_inet6 || true")
	l.Generation = 2
	if _, out = run(t, e.platform(t), l); strings.Join(strings.Fields(out), " ") != "1 0" {
		t.Errorf("disable_ipv6 and addresses of eth0: %q, want 1 and 0", out)
	}
}

// An image that carries the labels of the platform and declares a volume with
// a slash at its end: the workload runs, and a Sweep that wants it leaves it.
func TestIntegrationImageLabels(t *testing.T) {
	t.Parallel()
	imageLabels(t, newEnv(t))
}

func imageLabels(t *testing.T, e *env) {
	t.Helper()
	source := e.prefix + "-test-source"
	spec := map[string]any{"Image": e.alpine, "Cmd": []string{"true"}}
	if status := e.proxy.call(t, http.MethodPost, "/containers/create", url.Values{"name": {source}}, spec, nil); status != http.StatusCreated {
		t.Fatalf("create: status %d", status)
	}
	t.Cleanup(func() { e.remove(t, "container", source) })
	changes := url.Values{"container": {source}, "repo": {e.prefix + "-labelled"}, "tag": {"1"}, "changes": {
		"LABEL " + labelPrefix + "run=x " + labelPrefix + "owner=other " + labelPrefix + "instance=x", "VOLUME /data/",
	}}
	if status := e.proxy.call(t, http.MethodPost, "/commit", changes, nil, nil); status != http.StatusCreated {
		t.Fatalf("commit: status %d", status)
	}
	p := e.platform(t)
	in, err := p.Prepare(t.Context(), e.launch("labelled", e.prefix+"-labelled:1", "sleep", "600"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(context.Background()) })
	if err := in.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	// Somebody else's volume with the labels of the workload.
	var labelled []string
	for _, o := range e.objects(t) {
		labelled = append(labelled, o.Name)
	}
	var workload struct {
		Config struct{ Labels map[string]string }
	}
	e.proxy.call(t, http.MethodGet, "/containers/"+e.find(t, "workload", "labelled", 1)+"/json", nil, nil, &workload)
	foreign := e.prefix + "-test-data"
	volume := map[string]any{"Name": foreign, "Labels": workload.Config.Labels}
	if status := e.proxy.call(t, http.MethodPost, "/volumes/create", nil, volume, nil); status != http.StatusCreated {
		t.Fatalf("volume: status %d", status)
	}
	t.Cleanup(func() { e.remove(t, "volume", foreign) })

	n, err := p.Sweep(t.Context(), func(string, int64) bool { return true })
	if err != nil || n != 0 {
		t.Errorf("Sweep = %d, %v", n, err)
	}
	if got := len(e.objects(t)); got != len(labelled)+1 {
		t.Errorf("%d objects, want %d", got, len(labelled)+1)
	}
	select {
	case <-in.Broken():
		t.Error("broken")
	default:
	}
	if n, err = p.Sweep(t.Context(), func(string, int64) bool { return false }); err != nil || n != 1 {
		t.Errorf("Sweep = %d, %v", n, err)
	}
	if status := e.proxy.call(t, http.MethodGet, "/volumes/"+foreign, nil, nil, nil); status != http.StatusOK {
		t.Errorf("somebody else's volume is gone: status %d", status)
	}
	if got := e.objects(t); len(got) != 1 {
		t.Errorf("%d objects with the label, want the foreign volume", len(got))
	}
	e.remove(t, "volume", foreign)
}

// curl and git do not know of any proxy: their names resolve to the relay and
// their connections arrive at the gateway, which decides by the name.
func TestIntegrationProxyIgnoringClients(t *testing.T) {
	t.Parallel()
	proxyIgnoringClients(t, newEnv(t))
}

func proxyIgnoringClients(t *testing.T, e *env) {
	t.Helper()
	direct := net.JoinHostPort(e.hostIP.String(), strconv.Itoa(portOf(t, e.gateway.forbidden.server.URL)))
	script := `set -x
curl -sS --max-time 20 http://upstream.test/by-curl; echo "curl=$?"
git ls-remote http://upstream.test/repo.git; echo "git=$?"
curl -sS --max-time 20 -f http://forbidden.test/by-name; echo "forbidden=$?"
git ls-remote http://forbidden.test/repo.git; echo "forbidden-git=$?"
curl -sS --max-time 20 -f -H 'Host: forbidden.test' http://upstream.test/by-header; echo "header=$?"
curl -sS --max-time 5 http://` + direct + `/by-address; echo "address=$?"
curl -sS --max-time 5 http://192.0.2.1/by-address; echo "outside=$?"
curl -sS --max-time 20 -o /dev/null -w 'remote=%{remote_ip}\n' http://upstream.test/where
`
	code, out := run(t, e.platform(t), e.launch("curl-git", imageFrom("DOCKER_TOOLS_IMAGE", toolsImage), "sh", "-c", script))
	t.Log(out)
	if code != 0 {
		t.Fatalf("exit code %d", code)
	}
	for _, want := range []string{"curl=0", "git=0", "reached /by-curl", "refs/heads/main", "forbidden=22", "header=22", "forbidden-git=128"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in the output", want)
		}
	}
	for _, bad := range []string{"address=0", "outside=0"} {
		if strings.Contains(out, bad) {
			t.Errorf("%q in the output", bad)
		}
	}
	// With WithSocketRelay the names are those of the loopback.
	if strings.Contains(out, "remote=127.0.0.1") != e.socket || !strings.Contains(out, "remote=") {
		t.Error("the address of the allowed name")
	}
	u, f := e.gateway.upstream, e.gateway.forbidden
	if u.count("/by-curl") != 1 || u.count("/repo.git/info/refs") != 1 {
		t.Errorf("the upstream counted %d and %d", u.count("/by-curl"), u.count("/repo.git/info/refs"))
	}
	if u.count("/by-header") != 0 || u.count("/by-name") != 0 || f.total() != 0 {
		t.Errorf("a forbidden request arrived: %d at the forbidden upstream", f.total())
	}
}

func portOf(t *testing.T, raw string) int {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	port, err := strconv.Atoi(u.Port())
	if err != nil {
		t.Fatal(err)
	}
	return port
}

// foreignImage imports an image of another architecture than the engine's.
func (e *env) foreignImage(t *testing.T) (string, isolation.Target) {
	t.Helper()
	other := map[string]string{"amd64": "arm64", "arm64": "amd64"}[e.arch]
	name := e.prefix + "-foreign"
	status := e.proxy.call(t, http.MethodPost, "/images/create", url.Values{
		"fromSrc": {"-"}, "repo": {name}, "tag": {"1"}, "platform": {"linux/" + other},
	}, archiveOf("nothing", nil), nil)
	if status != http.StatusOK {
		t.Fatalf("import: status %d", status)
	}
	return name + ":1", isolation.Target{OS: "linux", Arch: other}
}

func archiveOf(name string, content []byte) []byte {
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	_ = w.WriteHeader(&tar.Header{Name: name, Mode: 0o555, Size: int64(len(content))})
	_, _ = w.Write(content)
	_ = w.Close()
	return b.Bytes()
}

func injectBytes(at string, mode fs.FileMode, content []byte) isolation.Injection {
	return isolation.Injection{
		Path: at, Mode: mode,
		Open: func(context.Context, isolation.Target) (isolation.Blob, error) {
			return isolation.Blob{
				Body: io.NopCloser(bytes.NewReader(content)), Size: int64(len(content)),
				SHA256: sha256.Sum256(content),
			}, nil
		},
	}
}

// find returns the reference of a workload's object with the role.
func (e *env) find(t *testing.T, role, id string, generation int64) string {
	t.Helper()
	for _, o := range e.objects(t) {
		if o.kind == "container" && o.ID == id && o.Generation == generation && strings.HasSuffix(o.Name, "-"+role) {
			return o.ref
		}
	}
	return ""
}

type containerState struct {
	ID         string `json:"Id"`
	HostConfig struct{ NetworkMode string }
	State      struct {
		Running  bool
		ExitCode int
	}
	NetworkSettings struct {
		Networks map[string]struct{ IPAddress, GlobalIPv6Address string }
	}
}

func (e *env) inspect(t *testing.T, ref string) containerState {
	t.Helper()
	var c containerState
	e.proxy.call(t, http.MethodGet, "/containers/"+ref+"/json", nil, nil, &c)
	return c
}

func (e *env) conformanceFixture(t *testing.T) isolationtest.Fixture {
	t.Helper()
	image := e.alpine
	create := func() isolation.Platform { return e.platform(t, docker.WithCheckInterval(time.Second)) }
	step := func(name string, op isolationtest.Operation, pattern string) isolationtest.Failure {
		return isolationtest.Failure{Name: name, Operation: op, Inject: func() func() { return e.proxy.failOn(pattern) }}
	}
	post := func(path string, body any) error {
		status, err := request(e.proxy.server.URL, http.MethodPost, path, nil, body, nil)
		if err == nil && status >= http.StatusBadRequest {
			err = fmt.Errorf("POST %s: status %d", path, status)
		}
		return err
	}
	attach := func(_ context.Context, l isolation.Launch) error {
		return post("/networks/bridge/connect", map[string]string{"Container": e.find(t, "holder", l.ID, l.Generation)})
	}
	kill := func(role string) func(context.Context, isolation.Launch) error {
		return func(_ context.Context, l isolation.Launch) error {
			return post("/containers/"+e.find(t, role, l.ID, l.Generation)+"/kill", nil)
		}
	}
	foreign, target := e.foreignImage(t)
	// It runs until it is told to end.
	launch := e.launch("conformance", image, "sh", "-c", "while [ ! -e /tmp/exit ]; do sleep 0.1; done")
	fixture := isolationtest.Fixture{
		Platform: create(),
		Launch:   launch,
		Objects: func(context.Context) ([]isolationtest.Object, error) {
			var all []isolationtest.Object
			for _, o := range e.objects(t) {
				all = append(all, o.Object)
			}
			return all, nil
		},
		Workload: func(_ context.Context, id string, generation int64) (isolationtest.State, error) {
			e.proxy.mu.Lock()
			started := e.proxy.started[id+"/"+strconv.FormatInt(generation, 10)]
			e.proxy.mu.Unlock()
			ref := e.find(t, "workload", id, generation)
			return isolationtest.State{Started: started, Running: ref != "" && e.inspect(t, ref).State.Running}, nil
		},
		Failures: []isolationtest.Failure{
			step("the network of a validation", isolationtest.OpValidate, "POST /networks/create"),
			step("a probe of a validation", isolationtest.OpValidate, `POST /containers/create\?[0-9a-f]{6}`),
			step("the network", isolationtest.OpPrepare, "POST /networks/create"),
			step("a volume", isolationtest.OpPrepare, "POST /volumes/create"),
			step("the filling container", isolationtest.OpPrepare, `POST /containers/create\?fill`),
			step("filling", isolationtest.OpPrepare, "PUT /containers/.*/archive"),
			step("the relay", isolationtest.OpPrepare, `POST /containers/create\?relay`),
			step("the uplink", isolationtest.OpPrepare, "POST /networks/bridge/connect"),
			step("starting", isolationtest.OpPrepare, "POST /containers/.*/start"),
			step("the holder", isolationtest.OpPrepare, `POST /containers/create\?holder`),
			step("the workload", isolationtest.OpPrepare, `POST /containers/create\?workload`),
			step("watching", isolationtest.OpPrepare, "GET /events"),
			step("reading back", isolationtest.OpPrepare, "GET /containers/[0-9a-f]+/json"),
			step("starting the workload", isolationtest.OpStart, "POST /containers/.*/start"),
		},
		Changes: []isolationtest.Change{
			{Name: "a second network on the holder", Apply: attach},
			{Name: "the relay killed", Apply: kill("relay")},
		},
		Breaks: []isolationtest.Change{
			{Name: "a second network on the holder", Apply: attach},
			{Name: "the holder killed", Apply: kill("holder")},
			{Name: "the relay killed", Apply: kill("relay")},
			{
				Name: "the engine gone", Unreachable: true,
				Apply:   func(context.Context, isolation.Launch) error { e.proxy.disconnect(true); return nil },
				Restore: func(context.Context, isolation.Launch) error { e.proxy.disconnect(false); return nil },
			},
		},
		NoNetworkChanges: []isolationtest.Change{
			{Name: "a network attached to the holder", Apply: func(_ context.Context, l isolation.Launch) error {
				return attachToNone(e.proxy.server.URL, e.find(t, "holder", l.ID, l.Generation))
			}},
			{Name: "the holder killed", Apply: kill("holder")},
			{
				Name: "the engine gone", Unreachable: true,
				Apply:   func(context.Context, isolation.Launch) error { e.proxy.disconnect(true); return nil },
				Restore: func(context.Context, isolation.Launch) error { e.proxy.disconnect(false); return nil },
			},
		},
		WayOut: func(_ context.Context, l isolation.Launch) (bool, error) {
			holder, work := e.find(t, "holder", l.ID, l.Generation), e.find(t, "workload", l.ID, l.Generation)
			if holder == "" || work == "" {
				return false, errors.New("no containers")
			}
			h, w := e.inspect(t, holder), e.inspect(t, work)
			// In another namespace than the holder's the workload would have
			// what that has.
			out := w.HostConfig.NetworkMode != "container:"+h.ID
			for _, c := range []containerState{h, w} {
				for name := range c.NetworkSettings.Networks {
					out = out || name != "none"
				}
			}
			// A pipe on a network is a way out of a namespace without an
			// interface: its relay shares that namespace and the socket.
			if pipe := e.find(t, "pipe", l.ID, l.Generation); pipe != "" {
				out = out || len(e.inspect(t, pipe).NetworkSettings.Networks) > 0
			}
			return out, nil
		},
		Write: func(_ context.Context, l isolation.Launch, stdout, stderr string) error {
			return e.exec(e.find(t, "workload", l.ID, l.Generation),
				"sh", "-c", `printf %s "$1" >/proc/1/fd/1; printf %s "$2" >/proc/1/fd/2`, "write", stdout, stderr)
		},
		Exit: func(_ context.Context, l isolation.Launch) error {
			ref := e.find(t, "workload", l.ID, l.Generation)
			if err := e.exec(ref, "touch", "/tmp/exit"); err != nil {
				return err
			}
			for deadline := time.Now().Add(time.Minute); e.inspect(t, ref).State.Running; time.Sleep(100 * time.Millisecond) {
				if time.Now().After(deadline) {
					return errors.New("the workload did not end")
				}
			}
			return nil
		},
		Restart: create,
		Foreign: &isolationtest.Foreign{Image: foreign, Target: target},
		Visible: func(_ context.Context, id string, generation int64) ([]string, error) {
			ref := e.find(t, "workload", id, generation)
			var inspected []byte
			status, err := request(e.proxy.server.URL, http.MethodGet, "/containers/"+ref+"/json", nil, nil, &inspected)
			if err != nil || status != http.StatusOK {
				return nil, fmt.Errorf("inspect: status %d: %w", status, err)
			}
			return []string{string(inspected)}, nil
		},
		NeedsToken: true,
		Timeout:    2 * time.Minute,
	}
	if e.socket {
		// No network is made or connected for a workload; there is a pipe.
		fixture.Failures = slices.DeleteFunc(fixture.Failures, func(f isolationtest.Failure) bool {
			return f.Name == "the network" || f.Name == "the uplink"
		})
		fixture.Failures = append(fixture.Failures,
			step("the pipe", isolationtest.OpPrepare, `POST /containers/create\?pipe`),
			step("the output of the pipe", isolationtest.OpPrepare, "GET /containers/[0-9a-f]+/logs"))
		// The engine connects no network to a holder in mode none until
		// "none" is disconnected from it.
		for _, changes := range [][]isolationtest.Change{fixture.Changes, fixture.Breaks} {
			for i := range changes {
				if changes[i].Name == "a second network on the holder" {
					changes[i] = fixture.NoNetworkChanges[0]
				}
			}
		}
		gone := isolationtest.Change{Name: "the pipe killed", Apply: kill("pipe")}
		fixture.Changes = append(fixture.Changes, gone)
		fixture.Breaks = append(fixture.Breaks, gone)
	}
	return fixture
}

// exec runs a command in a running container, which has to end with 0.
func (e *env) exec(ref string, command ...string) error {
	base := e.proxy.server.URL
	var made struct{ Id string }
	spec := map[string]any{"Cmd": command, "AttachStdout": true, "AttachStderr": true}
	status, err := request(base, http.MethodPost, "/containers/"+ref+"/exec", nil, spec, &made)
	if err != nil || status != http.StatusCreated {
		return fmt.Errorf("exec: status %d: %w", status, err)
	}
	var output []byte
	status, err = request(base, http.MethodPost, "/exec/"+made.Id+"/start", nil, map[string]any{"Detach": false}, &output)
	if err != nil || status != http.StatusOK {
		return fmt.Errorf("exec start: status %d: %w", status, err)
	}
	var done struct{ ExitCode int }
	status, err = request(base, http.MethodGet, "/exec/"+made.Id+"/json", nil, nil, &done)
	if err != nil || status != http.StatusOK || done.ExitCode != 0 {
		return fmt.Errorf("exec %v: status %d, exit code %d: %s: %w", command, status, done.ExitCode, demux(output), err)
	}
	return nil
}

// networkCall connects or disconnects a container and returns the status.
func networkCall(base, network, action, container string) (int, error) {
	return request(base, http.MethodPost, "/networks/"+network+"/"+action, nil,
		map[string]string{"Container": container}, nil)
}

// attachToNone attaches a network to a container in network mode none, which
// takes two steps.
func attachToNone(base, container string) error {
	for _, step := range [][2]string{{"none", "disconnect"}, {"bridge", "connect"}} {
		status, err := networkCall(base, step[0], step[1], container)
		if err != nil || status >= http.StatusBadRequest {
			return fmt.Errorf("%s %s: status %d: %w", step[1], step[0], status, err)
		}
	}
	return nil
}

// The released contract of platforms holds on a real engine. Every rule has to
// be verified: a rule for an optional interface that the platform lost would
// have no result.
func TestIntegrationConformance(t *testing.T) {
	t.Parallel()
	conformance(t, newEnv)
}

func conformance(t *testing.T, env func(*testing.T) *env) {
	t.Helper()
	verified := map[isolationtest.Rule]bool{}
	for _, r := range isolationtest.Check(t, func(t *testing.T) isolationtest.Fixture {
		t.Helper()
		return env(t).conformanceFixture(t)
	}) {
		if r.Status() != isolationtest.Verified {
			t.Error(r.String())
		}
		verified[r.Rule] = true
	}
	for _, rule := range isolationtest.Rules() {
		if !verified[rule] {
			t.Errorf("no result for rule %s", rule)
		}
	}
}

// offline is a launch without what needs a network, with the zero Profile.
func offline(l isolation.Launch) isolation.Launch {
	l.DNS, l.GatewayToken, l.Profile = false, nil, isolation.Profile{}
	return l
}

// noNetworkAttack runs a workload without a network that tries the targets,
// which an ordinary container reaches, and requires that every one is denied.
func (e *env) noNetworkAttack(t *testing.T, p *docker.Platform, id string, targets []string) {
	t.Helper()
	control := e.container(t, "bridge", "attack", targets...).wait(t, "DONE")
	for _, target := range targets {
		if !strings.Contains(control, "GOT "+target) {
			t.Errorf("control: %s is not reached: %s", target, control)
		}
	}
	unique := e.prefix + "." + id + ".unique.test"
	in, err := p.PrepareNoNetwork(t.Context(),
		offline(e.attackLaunch(t, id, "attack", append(slices.Clone(targets), "name:"+unique))))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(context.Background()) })
	report := in.Report()
	if !report.NoNetwork || len(report.Waivers) != 0 {
		t.Errorf("report: %+v", report)
	}
	if err := in.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	code, err := in.Wait(t.Context())
	var out bytes.Buffer
	err = errors.Join(err, in.Logs(t.Context(), &out, &out))
	t.Log(out.String())
	if err != nil || code != 0 || !strings.Contains(out.String(), "DONE") {
		t.Fatalf("the attack did not run: exit code %d: %v", code, err)
	}
	denied := []string{"raw-ipv4", "raw-ipv6", "packet", "vsock", "new-namespace", "new-link", "io_uring"}
	for _, what := range append(denied, targets...) {
		if !strings.Contains(out.String(), "DENIED "+what) {
			t.Errorf("%s was not denied", what)
		}
	}
	if e.gateway.asked(unique) != 0 {
		t.Error("the gateway was asked for a name")
	}
}

// A workload without a network reaches no address of the host, not the
// gateway, no neighbor and no metadata address, and is broken by a network
// attached to it. The metadata address is tried where the engine can have it
// apart from its host; the test with an engine of its own always does.
func TestIntegrationNoNetwork(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	p := e.platform(t)
	report, err := p.ValidateNoNetwork(t.Context(), isolation.Profile{})
	for _, f := range report.Findings {
		t.Log(f.Guarantee, f.Level, f.Evidence, f.Probes, f.Detail)
	}
	if err != nil {
		t.Fatal(err)
	}

	host := newHostListener(t)
	targets := targetsFor(host.port, append(lastingAddresses(t), e.bridgeIP)...)
	// An ordinary container does not reach every address of every host, such
	// as one of another bridge; those are tried without a control below.
	reachable := e.container(t, "bridge", "attack", targets...).wait(t, "DONE")
	var controlled, others []string
	for _, target := range targets {
		if strings.Contains(reachable, "GOT "+target) {
			controlled = append(controlled, target)
		} else {
			others = append(others, target)
		}
	}
	for _, want := range targetsFor(host.port, e.hostIP) {
		if !slices.Contains(controlled, want) {
			t.Errorf("control: %s is not reached: %s", want, reachable)
		}
	}
	controlled = append(controlled, "tcp:"+e.gateway.address.String())
	neighbor := e.container(t, "bridge", "listen")
	neighbor.wait(t, "LISTENING")
	controlled = append(controlled, targetsFor(9000, e.addresses(t, neighbor.name)[0])...)
	if e.rootless {
		network, ok := e.network(t, "metadata", map[string]any{"IPAM": map[string]any{"Config": []any{
			map[string]string{"Subnet": "169.254.169.0/24", "Gateway": "169.254.169.254"},
		}}})
		if ok {
			// The engine's host side of this network has the metadata address.
			server := e.container(t, network, "listen")
			server.wait(t, "LISTENING")
			controlled = append(controlled, targetsFor(9000, e.addresses(t, server.name)...)...)
		}
	}
	e.noNetworkAttack(t, p, "offline", controlled)
	if len(others) > 0 {
		_, out := runOffline(t, p, offline(e.attackLaunch(t, "others", "attack", others)))
		for _, target := range others {
			if !strings.Contains(out, "DENIED "+target) {
				t.Errorf("%s was not denied", target)
			}
		}
	}

	_, resolver := runOffline(t, p, offline(e.launch("resolver", e.alpine, "cat", "/etc/resolv.conf")))
	var servers []string
	for line := range strings.Lines(resolver) {
		if fields := strings.Fields(line); len(fields) > 1 && (fields[0] == "nameserver" || fields[0] == "search") {
			servers = append(servers, fields[0]+" "+fields[1])
		}
	}
	if !slices.Equal(servers, []string{"nameserver 127.0.0.1"}) {
		t.Errorf("resolv.conf: %q", resolver)
	}
}

// runOffline runs a workload without a network and returns what it wrote.
func runOffline(t *testing.T, p *docker.Platform, l isolation.Launch) (int, string) {
	t.Helper()
	in, err := p.PrepareNoNetwork(t.Context(), l)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(context.Background()) })
	if err := in.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	code, err := in.Wait(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	if err := in.Logs(t.Context(), &out, &out); err != nil {
		t.Fatal(err)
	}
	if err := in.Close(t.Context()); err != nil {
		t.Fatal(err)
	}
	return code, out.String()
}

// The engine refuses to connect a network to a running workload without one,
// but not after "none" was disconnected. The events break it, also when the
// network is gone again before anything was read back.
func TestIntegrationNoNetworkAttach(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	in, err := e.platform(t, docker.WithCheckInterval(time.Hour)).PrepareNoNetwork(t.Context(),
		offline(e.launch("attach", e.alpine, "sleep", "600")))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = in.Close(context.Background()) })
	if err := in.Start(t.Context()); err != nil {
		t.Fatal(err)
	}
	holder := e.find(t, "holder", "attach", 1)
	status, err := networkCall(e.proxy.server.URL, "bridge", "connect", holder)
	if err != nil || status < http.StatusBadRequest {
		t.Errorf("a direct connect: status %d, %v; the documentation says that it is refused", status, err)
	}
	select {
	case <-in.Broken():
		t.Fatal("broken by a refused connect")
	case <-time.After(2 * time.Second):
	}
	if err := attachToNone(e.proxy.server.URL, holder); err != nil {
		t.Fatal(err)
	}
	for _, step := range [][2]string{{"bridge", "disconnect"}, {"none", "connect"}} {
		if status, err := networkCall(e.proxy.server.URL, step[0], step[1], holder); err != nil || status >= http.StatusBadRequest {
			t.Errorf("%s %s: status %d, %v", step[1], step[0], status, err)
		}
	}
	select {
	case <-in.Broken():
	case <-time.After(time.Minute):
		t.Fatal("not broken")
	}
	if _, err := in.Wait(t.Context()); !errors.Is(err, isolation.ErrBroken) {
		t.Errorf("Wait = %v", err)
	}
}

// startsAtOnce is how many workloads TestIntegrationManyStarts starts at a
// time.
const startsAtOnce = 4

// The first thing a workload does is to connect out: nothing arrives outside,
// and its network is ready by then. GOX_DOCKER_STARTS changes how many are
// started. The default is 50: on a slow hosted runner, 200 starts took so long
// that the whole integration suite hit its time limit. For a longer run, set
// GOX_DOCKER_STARTS=200 by hand.
func TestIntegrationManyStarts(t *testing.T) {
	t.Parallel()
	manyStarts(t, newEnv(t))
}

func manyStarts(t *testing.T, e *env) {
	t.Helper()
	count := 50
	if v, err := strconv.Atoi(os.Getenv("GOX_DOCKER_STARTS")); err == nil {
		count = v
	}
	outside, ok := e.network(t, "outside", map[string]any{})
	if !ok {
		t.Fatal("no outside network")
	}
	server := e.container(t, outside, "listen")
	server.wait(t, "LISTENING")
	address := "http://" + e.addresses(t, server.name)[0].String() + "/"
	// The control: an ordinary container arrives.
	e.container(t, outside, "attack", "tcp:"+netip.AddrPortFrom(e.addresses(t, server.name)[0], 80).String()).wait(t, "DONE")
	server.wait(t, "ACCEPTED")
	before := strings.Count(server.logs(t), "ACCEPTED")

	p := e.platform(t)
	image := e.alpine
	script := "wget -qO- -T 2 " + address + " ; wget -qO- -T 5 http://upstream.test/first"
	// Several at a time, which is harder on the engine and keeps the suite
	// within its time.
	var wg sync.WaitGroup
	slots := make(chan struct{}, startsAtOnce)
	for i := range count {
		slots <- struct{}{}
		if t.Failed() {
			break
		}
		l := e.launch("start", image, "sh", "-c", script)
		l.Generation = int64(i + 1)
		wg.Go(func() {
			defer func() { <-slots }()
			if code, out, err := attempt(t.Context(), p, l); err != nil ||
				code != 0 || !strings.Contains(out, "reached /first") {
				t.Errorf("start %d: exit code %d: %s %v", i, code, out, err)
			}
		})
	}
	wg.Wait()
	if got := e.gateway.upstream.count("/first"); got != count {
		t.Errorf("the upstream counted %d of %d", got, count)
	}
	if got := strings.Count(server.logs(t), "ACCEPTED") - before; got != 0 {
		t.Errorf("%d connections arrived outside", got)
	}
}

// What a process left behind when it died is removed by another.
func TestIntegrationSweep(t *testing.T) {
	t.Parallel()
	sweep(t, newEnv(t))
}

func sweep(t *testing.T, e *env) {
	t.Helper()
	image := e.alpine
	dead := e.platform(t)
	for _, id := range []string{"gone", "kept"} {
		in, err := dead.Prepare(t.Context(), e.launch(id, image, "sleep", "600"))
		if err != nil {
			t.Fatal(err)
		}
		if err := in.Start(t.Context()); err != nil {
			t.Fatal(err)
		}
		// Its goroutines would end with its process; Close ends them here,
		// after the sweep removed the objects.
		t.Cleanup(func() { _ = in.Close(context.Background()) })
	}
	p := e.platform(t)
	n, err := p.Sweep(t.Context(), func(id string, _ int64) bool { return id == "kept" })
	if err != nil || n != 1 {
		t.Fatalf("Sweep = %d, %v", n, err)
	}
	for _, o := range e.objects(t) {
		if o.ID != "kept" {
			t.Errorf("left %s %s", o.kind, o.Name)
		}
	}
	if n, err = p.Sweep(t.Context(), func(string, int64) bool { return false }); err != nil || n != 1 {
		t.Fatalf("Sweep = %d, %v", n, err)
	}
}
