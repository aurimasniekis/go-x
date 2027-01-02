//go:build integration && linux && (amd64 || arm64)

// The test of this file runs against a real Docker Engine, with a gateway in
// this process. The containers must reach one address of this host;
// GOX_DOCKER_GATEWAY_IP overrides which.
//
// It is opt-in: go test -tags integration -run TestIntegration ./...
// DOCKER_HOST selects the engine.
package workload_test

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/binary"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/network/relay"
	"github.com/aurimasniekis/go-x/pki/trust"
	"github.com/aurimasniekis/go-x/workload/bootstrap"
	workload "github.com/aurimasniekis/go-x/workload/core"
	"github.com/aurimasniekis/go-x/workload/docker"
	"github.com/aurimasniekis/go-x/workload/isolation"
)

// An image with a shell, curl and git.
const toolsImage = "buildpack-deps:bookworm-scm@sha256:f72a59dae9cb6862c944362ab93ec2d99cda8d2b8dbbabfb4b0b8a2ae832ebae"

const (
	upstreamName = "upstream.test"
	proxyName    = "proxy.test"
	proxyPort    = 3128
)

// authority is the CA that the gateway answers with.
type authority struct {
	key  *ecdsa.PrivateKey
	cert *x509.Certificate
}

func newAuthority(t *testing.T) authority {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "integration authority"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return authority{key: key, cert: cert}
}

func (a authority) leaf(t *testing.T, name string) tls.Certificate {
	t.Helper()
	template := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: name}, DNSNames: []string{name},
		NotBefore: a.cert.NotBefore, NotAfter: a.cert.NotAfter,
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, a.cert, &a.key.PublicKey, a.key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: a.key}
}

// gate is a gateway and the Access of the same application: a token works
// from its grant until it is revoked.
type gate struct {
	roots trust.Bundle
	relay docker.Gateway

	mu      sync.Mutex
	tokens  map[string]bool
	granted []string
	hits    []string // "port host path" of what was let through
	held    chan struct{}
	release chan struct{}
}

// secretPrefix starts every token, so that a test can search for all of them.
const secretPrefix = "it-lease-"

func (g *gate) Grant(context.Context, workload.Start) (workload.Grant, error) {
	token := secretPrefix + strings.ToLower(rand.Text())
	g.mu.Lock()
	g.tokens[token] = true
	g.granted = append(g.granted, token)
	g.mu.Unlock()
	return workload.Grant{
		Token: token, Roots: g.roots,
		ProxyURL: "http://" + net.JoinHostPort(proxyName, strconv.Itoa(proxyPort)),
		Revoke: func(context.Context) error {
			g.mu.Lock()
			defer g.mu.Unlock()
			delete(g.tokens, token)
			return nil
		},
	}, nil
}

func (g *gate) live() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.tokens)
}

func (g *gate) allowed(c net.Conn) bool {
	rc, ok := c.(*relay.Conn)
	if !ok {
		return false
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.tokens[rc.Token()]
}

func (g *gate) seen() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return append([]string(nil), g.hits...)
}

type gateConnKey struct{}

// serve answers a request, after it has checked the token of its stream again:
// a connection that is still open does not outlive a revocation.
func (g *gate) serve(w http.ResponseWriter, r *http.Request) {
	c, _ := r.Context().Value(gateConnKey{}).(net.Conn)
	if tc, ok := c.(*tls.Conn); ok {
		c = tc.NetConn()
	}
	if !g.allowed(c) {
		http.Error(w, "revoked", http.StatusForbidden)
		return
	}
	if name, _, _ := strings.Cut(r.Host, ":"); name != upstreamName {
		http.Error(w, "forbidden by the gateway", http.StatusForbidden)
		return
	}
	_, port, _ := net.SplitHostPort(c.LocalAddr().String())
	g.mu.Lock()
	g.hits = append(g.hits, port+" "+r.URL.Path)
	g.mu.Unlock()
	if r.URL.Path == "/hold" {
		g.held <- struct{}{}
		<-g.release
	}
	_, _ = fmt.Fprintf(w, "reached %s on %s\n", r.URL.Path, port) //nolint:gosec // G705: plain text to the test's curl
}

// gatePort hands the TCP streams to two servers, by the port that the workload
// connected to.
type gatePort struct {
	net.Listener
	conns chan net.Conn
	done  chan struct{}
}

func (l *gatePort) Accept() (net.Conn, error) {
	select {
	case c := <-l.conns:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *gatePort) Close() error { return nil }

func newGate(t *testing.T, ip netip.Addr) *gate {
	t.Helper()
	managed := newAuthority(t)
	bundle, err := trust.New(managed.cert)
	if err != nil {
		t.Fatal(err)
	}
	g := &gate{roots: bundle, tokens: map[string]bool{}, held: make(chan struct{}, 1), release: make(chan struct{})}

	// The relay's certificate is from another CA than the workload trusts.
	relayCA := newAuthority(t)
	raw, err := (&net.ListenConfig{}).Listen(t.Context(), "tcp4", net.JoinHostPort(ip.String(), "0"))
	if err != nil {
		t.Fatal(err)
	}
	g.relay = docker.Gateway{
		Address: netip.MustParseAddrPort(raw.Addr().String()), ServerName: "gateway.test",
		RootsPEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: relayCA.cert.Raw}),
	}
	listener, err := relay.NewListener(raw, &tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{relayCA.leaf(t, "gateway.test")},
	})
	if err != nil {
		t.Fatal(err)
	}

	server := func() *http.Server {
		return &http.Server{
			ReadHeaderTimeout: 10 * time.Second, Handler: http.HandlerFunc(g.serve),
			// The platform's probe opens connections and closes them.
			ErrorLog:    log.New(io.Discard, "", 0),
			ConnContext: func(ctx context.Context, c net.Conn) context.Context { return context.WithValue(ctx, gateConnKey{}, c) },
		}
	}
	plain, secure := server(), server()
	secure.TLSConfig = &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{managed.leaf(t, upstreamName)}}
	done := make(chan struct{})
	tcp := listener.Service(relay.TCP)
	plainStreams := &gatePort{Listener: tcp, conns: make(chan net.Conn), done: done}
	secureStreams := &gatePort{Listener: tcp, conns: make(chan net.Conn), done: done}
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	wg.Go(func() { _ = listener.Serve(ctx) })
	wg.Go(func() { _ = plain.Serve(plainStreams) })
	wg.Go(func() { _ = secure.ServeTLS(secureStreams, "", "") })
	wg.Go(func() {
		for {
			c, err := tcp.Accept()
			if err != nil {
				return
			}
			to := plainStreams.conns
			if _, port, _ := net.SplitHostPort(c.LocalAddr().String()); port == "443" {
				to = secureStreams.conns
			}
			select {
			case to <- c:
			case <-done:
				_ = c.Close()
			}
		}
	})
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
		close(done)
		cancel()
		_ = plain.Close()
		_ = secure.Close()
		wg.Wait()
	})
	return g
}

// resolve answers the queries of one stream: the two names of the test with
// the address the query arrived at, every other name as not existing.
func (g *gate) resolve(c net.Conn) {
	defer func() { _ = c.Close() }()
	if !g.allowed(c) {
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
		answer := answerDNS(query, arrival.Addr())
		if answer == nil {
			return
		}
		if _, err := c.Write(append(binary.BigEndian.AppendUint16(nil, uint16(len(answer))), answer...)); err != nil {
			return
		}
	}
}

func answerDNS(query []byte, address netip.Addr) []byte {
	if len(query) < 17 {
		return nil
	}
	var labels []string
	i := 12
	for i < len(query) && query[i] != 0 {
		n := int(query[i])
		if i+1+n > len(query) {
			return nil
		}
		labels = append(labels, string(query[i+1:i+1+n]))
		i += 1 + n
	}
	end := i + 5
	if end > len(query) {
		return nil
	}
	name := strings.ToLower(strings.Join(labels, "."))
	known := name == upstreamName || name == proxyName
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
	return answer
}

// engine is the Engine API of DOCKER_HOST.
type engine struct {
	url    string
	client *http.Client
}

func newEngine(t *testing.T) engine {
	t.Helper()
	network, address := "unix", "/var/run/docker.sock"
	if host := os.Getenv("DOCKER_HOST"); host != "" {
		u, err := url.Parse(host)
		if err != nil {
			t.Fatal(err)
		}
		if network, address = "tcp", u.Host; u.Scheme == "unix" {
			network, address = "unix", u.Path
		}
	}
	return engine{url: "http://docker", client: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, address)
		},
	}}}
}

func (e engine) get(t *testing.T, path string, out any) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, e.url+"/v1.48"+path, nil)
	if err != nil {
		t.Fatal(err)
	}
	res, err := e.client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = res.Body.Close() }()
	if err := json.NewDecoder(res.Body).Decode(out); err != nil {
		t.Fatalf("%s: %v", path, err)
	}
}

// objects lists the containers, networks and volumes whose names start with
// the prefix.
func (e engine) objects(t *testing.T, prefix string) []string {
	t.Helper()
	var containers []struct{ Names []string }
	var networks []struct{ Name string }
	var volumes struct{ Volumes []struct{ Name string } }
	e.get(t, "/containers/json?all=1", &containers)
	e.get(t, "/networks", &networks)
	e.get(t, "/volumes", &volumes)
	var names []string
	for _, c := range containers {
		names = append(names, c.Names...)
	}
	for _, n := range networks {
		names = append(names, n.Name)
	}
	for _, v := range volumes.Volumes {
		names = append(names, v.Name)
	}
	var mine []string
	for _, n := range names {
		if strings.HasPrefix(strings.TrimPrefix(n, "/"), prefix+"-") {
			mine = append(mine, n)
		}
	}
	return mine
}

// gatewayIP is an address of this host that the containers reach.
func (e engine) gatewayIP(t *testing.T) (netip.Addr, string) {
	t.Helper()
	var info struct {
		Architecture    string
		SecurityOptions []string
	}
	e.get(t, "/info", &info)
	arch := map[string]string{"x86_64": "amd64", "aarch64": "arm64"}[info.Architecture]
	if v := os.Getenv("GOX_DOCKER_GATEWAY_IP"); v != "" {
		return netip.MustParseAddr(v), arch
	}
	// The bridge of a rootless engine is not on the host.
	if !strings.Contains(strings.Join(info.SecurityOptions, " "), "name=rootless") {
		var bridge struct {
			IPAM struct{ Config []struct{ Gateway string } }
		}
		e.get(t, "/networks/bridge", &bridge)
		for _, c := range bridge.IPAM.Config {
			if a, err := netip.ParseAddr(c.Gateway); err == nil && a.Is4() {
				return a, arch
			}
		}
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		t.Fatal(err)
	}
	for _, i := range interfaces {
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 || strings.HasPrefix(i.Name, "docker") ||
			strings.HasPrefix(i.Name, "br-") || strings.HasPrefix(i.Name, "veth") {
			continue
		}
		addresses, _ := i.Addrs()
		for _, a := range addresses {
			if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Is4() && p.Addr().IsGlobalUnicast() {
				return p.Addr(), arch
			}
		}
	}
	t.Fatal("no address for the containers to reach")
	return netip.Addr{}, ""
}

// helperBinary builds the helper binary from the module that this one
// requires.
func helperBinary(t *testing.T, arch string) bootstrap.BinaryProvider {
	t.Helper()
	out := filepath.Join(t.TempDir(), "bootstrap")
	cmd := exec.CommandContext(t.Context(), "go", "build", "-trimpath", "-o", out,
		"github.com/aurimasniekis/go-x/workload/bootstrap/cmd/bootstrap")
	cmd.Env = append(os.Environ(), "GOOS=linux", "GOARCH="+arch, "CGO_ENABLED=0")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("go build: %v: %s", err, output)
	}
	content, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	provider, err := bootstrap.FromBytes(bootstrap.Target{OS: "linux", Arch: arch}, content)
	if err != nil {
		t.Fatal(err)
	}
	return provider
}

func logs(t *testing.T, w *workload.Workload) string {
	t.Helper()
	var out bytes.Buffer
	if err := w.Logs(context.Background(), &out, &out); err != nil {
		t.Fatal(err)
	}
	return out.String()
}

// run starts s, waits for its end and returns what it wrote.
func run(t *testing.T, r *workload.Runner, s workload.Spec) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
	defer cancel()
	w, err := r.Start(ctx, s)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		if err := w.Close(context.Background()); err != nil {
			t.Error(err)
		}
	}()
	code, err := w.Wait(ctx)
	out := logs(t, w)
	t.Log(out)
	if code != 0 || err != nil {
		t.Fatalf("exit code %d, %v", code, err)
	}
	return out
}

func TestIntegration(t *testing.T) { //nolint:paralleltest // one engine, and what is left on it is counted
	e := newEngine(t)
	ip, arch := e.gatewayIP(t)
	g := newGate(t, ip)
	binaries := helperBinary(t, arch)
	image := toolsImage
	if v := os.Getenv("DOCKER_TOOLS_IMAGE"); v != "" {
		image = v
	}
	prefix := fmt.Sprintf("goxwl%d", os.Getpid())
	platform, err := docker.New(docker.Engine{URL: e.url, Client: e.client}, g.relay, binaries, docker.WithNamePrefix(prefix))
	if err != nil {
		t.Fatal(err)
	}
	runner := func(opts ...workload.Option) *workload.Runner {
		r, err := workload.New(platform, binaries, g, opts...)
		if err != nil {
			t.Fatal(err)
		}
		return r
	}
	waived := workload.WithProfile(isolation.Profile{Waive: map[isolation.Guarantee]string{
		isolation.NoHost: "the integration test accepts what no attempt can show",
	}})
	// Whatever a test leaves is removed, and fails it.
	t.Cleanup(func() {
		if left := e.objects(t, prefix); len(left) != 0 {
			t.Errorf("left on the engine: %v", left)
			_, _ = platform.Sweep(context.Background(), func(string, int64) bool { return false })
		}
		if n := g.live(); n != 0 {
			t.Errorf("%d grants still work", n)
		}
	})

	t.Run("an image alone is refused", func(t *testing.T) {
		_, err := runner().Start(t.Context(), workload.Spec{Image: image, Command: []string{"true"}})
		refused, ok := errors.AsType[*isolation.RefusedError](err)
		if !ok {
			t.Fatalf("error = %v", err)
		}
		if len(refused.Problems) != 1 || refused.Problems[0].Guarantee != isolation.NoHost {
			t.Errorf("problems = %+v", refused.Problems)
		}
		if len(g.granted) != 0 {
			t.Error("a grant was made for a refused workload")
		}
	})

	r := runner(waived)
	// Everything that the workload can read, searched for a token.
	const look = `env; cat /proc/*/environ /proc/*/cmdline 2>/dev/null | tr '\0' '\n'
cat /run/bootstrap/config.json; echo
ls -lR /run/bootstrap
grep -rl 'it-le[a]se-' / --exclude-dir=proc --exclude-dir=sys --exclude-dir=dev 2>/dev/null | sed 's/^/holds-a-tok""en: /'
echo "searched as $(id -u)"
grep -rl 'BEGIN CERTIF[I]CATE' /run/bootstrap | sed 's/^/holds-a-certificate: /'
cat /proc/mounts
curl -sS --max-time 20 --noproxy '*' https://upstream.test/transparent; echo "transparent=$?"
curl -sS --max-time 20 http://upstream.test/by-proxy; echo "proxy=$?"
curl -sS --max-time 5 --noproxy '*' http://192.0.2.1/; echo "outside=$?"
`
	for _, tt := range []struct {
		name     string
		readOnly bool
		user     string // "" is the image's, which is root
		uid      string
	}{{"writable root, as root", false, "", "0"}, {"read-only root, as nobody", true, "65534", "65534"}} {
		t.Run(tt.name, func(t *testing.T) {
			before := len(g.seen())
			out := run(t, r, workload.Spec{
				Image: image, Command: []string{"sh", "-c", look}, ReadOnly: tt.readOnly, User: tt.user,
			})
			for _, want := range []string{
				"reached /transparent on 443", "transparent=0", "reached /by-proxy on 3128", "proxy=0", "searched as " + tt.uid + "\n",
				// The control of the search: it does find what files hold.
				"holds-a-certificate: /run/bootstrap/trust/full.pem\n",
				"HTTPS_PROXY=http://proxy.test:3128", "SSL_CERT_FILE=/run/bootstrap/trust/full.pem",
			} {
				if !strings.Contains(out, want) {
					t.Errorf("no %q in the output", want)
				}
			}
			if strings.Contains(out, secretPrefix) || strings.Contains(out, "outside=0") ||
				strings.Contains(out, "holds-a-token: ") {
				t.Error("the workload saw a token or reached an address outside")
			}
			if got := g.seen()[before:]; len(got) != 2 {
				t.Errorf("the gateway let %v through", got)
			}
		})
	}

	t.Run("revoke and close", func(t *testing.T) {
		before := len(g.seen())
		w, err := r.Start(t.Context(), workload.Spec{Image: image, Command: []string{
			"sh", "-c",
			`curl -sS --max-time 60 http://upstream.test/hold; curl -sS --max-time 20 -f http://upstream.test/after; echo "after=$?"; sleep 600`,
		}})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = w.Close(context.Background()) }()
		select {
		case <-g.held:
		case <-time.After(time.Minute):
			t.Fatalf("no request: %s", logs(t, w))
		}
		if err := w.Revoke(t.Context()); err != nil {
			t.Fatal(err)
		}
		g.release <- struct{}{}
		var out string
		for end := time.Now().Add(time.Minute); !strings.Contains(out, "after=") && time.Now().Before(end); {
			time.Sleep(200 * time.Millisecond) // the engine has no event for output
			out = logs(t, w)
		}
		if !strings.Contains(out, "after=") || strings.Contains(out, "after=0") {
			t.Errorf("output after the revocation: %s", out)
		}
		if got := g.seen()[before:]; len(got) != 1 {
			t.Errorf("the gateway let %v through", got)
		}
		if err := w.Close(t.Context()); err != nil {
			t.Fatal(err)
		}
		if left := e.objects(t, prefix); len(left) != 0 {
			t.Errorf("left after Close: %v", left)
		}
	})

	t.Run("without a network", func(t *testing.T) {
		granted := len(g.granted)
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Minute)
		defer cancel()
		// No waiver: without a network the engine can show every guarantee.
		w, err := runner().Start(ctx, workload.Spec{
			Image: image, Isolation: workload.Isolation{Network: workload.NoNetwork},
			Command: []string{"sh", "-c", `env; ls /run/bootstrap 2>/dev/null; echo "routes=$(tail -n +2 /proc/net/route | wc -l)"
curl -sS --max-time 5 http://` + g.relay.Address.String() + `/; echo "gateway=$?"
curl -sS --max-time 5 http://upstream.test/; echo "name=$?"`},
		})
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = w.Close(context.Background()) }()
		var followed bytes.Buffer // both streams are one log on a Docker Engine, or two
		var errOut bytes.Buffer
		if err := w.FollowLogs(ctx, &followed, &errOut); err != nil {
			t.Fatal(err)
		}
		out := followed.String()
		t.Log(out, errOut.String())
		if code, err := w.Wait(ctx); code != 0 || err != nil {
			t.Fatalf("exit code %d, %v", code, err)
		}
		if !w.Report().NoNetwork {
			t.Error("the report says that there is a network")
		}
		// curl: 7 is no connection, 6 no address for the name.
		for _, want := range []string{"routes=0\n", "gateway=7\n", "name=6\n"} {
			if !strings.Contains(out, want) {
				t.Errorf("no %q in the output", want)
			}
		}
		for _, unwanted := range []string{"_PROXY=", "_proxy=", "SSL_CERT_FILE=", "config.json", secretPrefix} {
			if strings.Contains(out, unwanted) {
				t.Errorf("%q in the output", unwanted)
			}
		}
		if len(g.granted) != granted {
			t.Error("a grant was made")
		}
		if err := w.Close(ctx); err != nil {
			t.Fatal(err)
		}
		if left := e.objects(t, prefix); len(left) != 0 {
			t.Errorf("left after Close: %v", left)
		}
	})

	t.Run("a start that fails", func(t *testing.T) {
		_, err := r.Start(t.Context(), workload.Spec{Image: image, Command: []string{"true"}, User: "nobody-by-this-name"})
		if err == nil {
			t.Fatal("started")
		}
		if left := e.objects(t, prefix); len(left) != 0 || g.live() != 0 {
			t.Errorf("left: %v, %d grants (%v)", left, g.live(), err)
		}
	})

	t.Run("sweep", func(t *testing.T) {
		left, err := r.Start(t.Context(), workload.Spec{ID: "left", Image: image, Command: []string{"sleep", "600"}})
		if err != nil {
			t.Fatal(err)
		}
		// Another Runner, as after a restart of the program.
		other := runner(waived)
		n, err := other.Sweep(t.Context(), func(string, int64) bool { return false })
		if n != 1 || err != nil {
			t.Errorf("Sweep = %d, %v", n, err)
		}
		if objects := e.objects(t, prefix); len(objects) != 0 {
			t.Errorf("left after Sweep: %v", objects)
		}
		if err := left.Close(context.Background()); err != nil {
			t.Error(err)
		}
	})
}
