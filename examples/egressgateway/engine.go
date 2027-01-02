package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/docker"
	"github.com/aurimasniekis/go-x/workload/isolation"
)

// apiVersion is the Engine API version of the few calls made here.
const apiVersion = "/v1.48"

var errEngine = errors.New("engine")

// containerHost is what runs the containers, as far as the node needs it.
type containerHost struct {
	// address is where containers reach this program.
	address netip.Addr
	// binaries is the helper binary that runs inside and beside a container.
	binaries bootstrap.BinaryProvider
	// platform starts workloads whose relays connect to gateway.
	platform func(gateway docker.Gateway) (isolation.Platform, error)
	// cleanup removes what the platform leaves on purpose.
	cleanup func(context.Context) error
}

// engine is the Docker Engine of DOCKER_HOST.
type engine struct {
	client *http.Client
}

// newEngine reaches a local engine over its Unix socket. A TCP endpoint without
// TLS gives the whole machine to whoever reaches it, so none is taken.
func newEngine(host string) (engine, error) {
	if host == "" {
		host = "unix:///var/run/docker.sock"
	}
	u, err := url.Parse(host)
	if err != nil || u.Scheme != "unix" || u.Path == "" {
		return engine{}, fmt.Errorf("%w: DOCKER_HOST has to be empty or unix://…, the socket of an engine on this machine", errConfig)
	}
	return engine{client: &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", u.Path)
		},
	}}}, nil
}

// call does one request and decodes the answer into out, if it is not nil.
func (e engine) call(ctx context.Context, method, path string, out any) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, method, "http://docker"+apiVersion+path, nil)
	if err != nil {
		return fmt.Errorf("engine: %w", err)
	}
	res, err := e.client.Do(req)
	if err != nil {
		return fmt.Errorf("engine: %w", err)
	}
	defer func() { _ = res.Body.Close() }()
	if res.StatusCode >= http.StatusMultipleChoices {
		message, _ := io.ReadAll(io.LimitReader(res.Body, 512))
		return fmt.Errorf("%w: %s %s: %s: %q", errEngine, method, path, res.Status, message)
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(res.Body, 1<<20)).Decode(out); err != nil {
		return fmt.Errorf("engine: %s %s: %w", method, path, err)
	}
	return nil
}

// address is an IPv4 address of this machine that containers reach: the gateway
// of the default bridge, or, with a rootless engine, whose bridges are not on
// this machine, the address of a network interface.
func (e engine) address(ctx context.Context) (netip.Addr, error) {
	var info struct{ SecurityOptions []string }
	if err := e.call(ctx, http.MethodGet, "/info", &info); err != nil {
		return netip.Addr{}, err
	}
	if !strings.Contains(strings.Join(info.SecurityOptions, " "), "name=rootless") {
		var bridge struct {
			IPAM struct{ Config []struct{ Gateway string } }
		}
		if err := e.call(ctx, http.MethodGet, "/networks/bridge", &bridge); err != nil {
			return netip.Addr{}, err
		}
		for _, c := range bridge.IPAM.Config {
			if a, err := netip.ParseAddr(c.Gateway); err == nil && a.Is4() {
				return a, nil
			}
		}
	}
	interfaces, err := net.Interfaces()
	if err != nil {
		return netip.Addr{}, fmt.Errorf("network interfaces: %w", err)
	}
	for _, i := range interfaces {
		virtual := slices.ContainsFunc([]string{"docker", "br-", "veth"}, func(p string) bool { return strings.HasPrefix(i.Name, p) })
		if i.Flags&net.FlagUp == 0 || i.Flags&net.FlagLoopback != 0 || virtual {
			continue
		}
		addresses, err := i.Addrs()
		if err != nil {
			continue
		}
		for _, a := range addresses {
			if p, err := netip.ParsePrefix(a.String()); err == nil && p.Addr().Is4() && p.Addr().IsGlobalUnicast() {
				return p.Addr(), nil
			}
		}
	}
	return netip.Addr{}, fmt.Errorf("%w: no address for containers to reach this machine: give one with -docker-gateway", errConfig)
}

// removeHelperImages removes the images that the platform imported for its
// helper containers. It keeps them for the next run; this program leaves
// nothing of its own behind.
func (e engine) removeHelperImages(ctx context.Context, prefix string) error {
	var images []struct{ RepoTags []string }
	filters := url.QueryEscape(`{"reference":["` + prefix + `-helper"]}`)
	if err := e.call(ctx, http.MethodGet, "/images/json?filters="+filters, &images); err != nil {
		return err
	}
	var failed []error
	for _, image := range images {
		for _, tag := range image.RepoTags {
			if strings.HasPrefix(tag, prefix+"-helper:") {
				failed = append(failed, e.call(ctx, http.MethodDelete, "/images/"+tag, nil))
			}
		}
	}
	return errors.Join(failed...)
}

// buildHelper builds the helper binary from the module that this one requires,
// with the module's own build command. A real application runs that command
// when it is built and embeds the result; see the guides of workload/bootstrap.
func buildHelper(ctx context.Context, out string) (bootstrap.BinaryProvider, error) {
	cmd := exec.CommandContext(ctx, "go", "tool", "bootstrapbuild", "-out", out)
	cmd.WaitDelay = 5 * time.Second
	if output, err := cmd.CombinedOutput(); err != nil {
		return nil, fmt.Errorf("build the helper binary (run the program with Go, from its directory): %w: %s", err, output)
	}
	provider, err := bootstrap.FromFS(os.DirFS(out))
	if err != nil {
		return nil, fmt.Errorf("helper binary: %w", err)
	}
	return provider, nil
}

// gatewayAddress reads -docker-gateway. A container cannot reach a loopback
// address of this machine.
func gatewayAddress(s string) (netip.Addr, error) {
	a, err := netip.ParseAddr(s)
	if err != nil || !a.Is4() || a.IsLoopback() || a.IsUnspecified() {
		return netip.Addr{}, fmt.Errorf("%w: -docker-gateway has to be an IPv4 address of this machine that containers reach, not %q", errConfig, s)
	}
	return a, nil
}

// dockerHost is the containerHost of the engine of DOCKER_HOST. address
// overrides where containers reach this machine.
func (n *Node) dockerHost(ctx context.Context, prefix, address string) (containerHost, error) {
	var none containerHost
	var given netip.Addr
	if address != "" {
		var err error
		if given, err = gatewayAddress(address); err != nil {
			return none, err
		}
	}
	e, err := newEngine(os.Getenv("DOCKER_HOST"))
	if err != nil {
		return none, err
	}
	n.onClose(e.client.CloseIdleConnections)
	if err := e.call(ctx, http.MethodGet, "/version", nil); err != nil {
		return none, fmt.Errorf("no usable Docker Engine: %w", err)
	}
	h := containerHost{address: given, cleanup: func(ctx context.Context) error { return e.removeHelperImages(ctx, prefix) }}
	if address == "" {
		if h.address, err = e.address(ctx); err != nil {
			return none, err
		}
	}
	if h.binaries, err = buildHelper(ctx, filepath.Join(n.dir, "bootstrap")); err != nil {
		return none, err
	}
	h.platform = func(gateway docker.Gateway) (isolation.Platform, error) {
		p, err := docker.New(docker.Engine{URL: "http://docker", Client: e.client}, gateway, h.binaries,
			docker.WithNamePrefix(prefix),
			docker.WithLogLimit(outputLimit),
			docker.WithLogger(n.log.With("component", "docker")),
		)
		if err != nil {
			return nil, fmt.Errorf("docker platform: %w", err)
		}
		return p, nil
	}
	return h, nil
}
