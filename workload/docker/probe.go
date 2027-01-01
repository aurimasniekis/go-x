package docker

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/probe"
)

const (
	probeUser    = "0:0" // the most that a workload can run as
	probeTimeout = 2000  // milliseconds for each attempt
	maxProbe     = 1 << 20
)

var errProbe = errors.New("docker: the probe failed")

// probeRun is one run of the probe in a container of its own.
type probeRun struct {
	set      objectSet
	helper   string
	host     hostConfig
	endpoint *networkingConfig
	// box reads the input from its files volume, mounted as a single file;
	// nil copies the input into the container.
	box *sandbox
}

// runProbe runs the probe and removes its container.
func (p *Platform) runProbe(ctx context.Context, r probeRun, in probe.Input) (out probe.Output, err error) {
	in.TimeoutMillis = probeTimeout
	content, err := json.Marshal(in)
	if err != nil {
		return out, fmt.Errorf("docker: encode probe input: %w", err)
	}
	const input = "/run/probe.json"
	if r.box != nil {
		if err := p.putFiles(ctx, r.box.filesID, "/files", map[string][]byte{"probe.json": content}); err != nil {
			return out, err
		}
		r.host.Mounts = []mount{{
			Type: "volume", Source: r.box.filesVolume, Target: input, ReadOnly: true,
			VolumeOptions: &volumeOptions{NoCopy: true, Subpath: "probe.json"},
		}}
	}
	id, err := p.createContainer(ctx, r.set, "probe-"+randomHex(3), containerCreate{
		Image: r.helper, Entrypoint: []string{binaryPath, "probe", "--input", input}, User: probeUser,
		HostConfig: r.host, NetworkingConfig: r.endpoint,
	})
	if err != nil {
		return out, err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), p.callTimeout)
		defer cancel()
		if rerr := p.removeContainer(cleanup, id); rerr != nil {
			err = errors.Join(err, fmt.Errorf("docker: remove the probe: %w", rerr))
		}
	}()
	if r.box == nil {
		if err := p.putFiles(ctx, id, "/", map[string][]byte{input[1:]: content}); err != nil {
			return out, err
		}
	}
	if err := p.startContainer(ctx, id); err != nil {
		return out, err
	}
	waitCtx, cancel := context.WithTimeout(ctx, p.callTimeout)
	defer cancel()
	code, err := p.wait(waitCtx, id)
	if err != nil {
		return out, err
	}
	var stdout, stderr bytes.Buffer
	if err := p.logs(waitCtx, id, &stdout, &stderr, maxProbe); err != nil {
		return out, err
	}
	if code != 0 {
		return out, fmt.Errorf("%w with exit code %d: %s", errProbe, code, clean(stderr.String()))
	}
	return parseProbe(stdout.Bytes(), in)
}

// parseProbe reads the output of the probe, which has to answer every target.
func parseProbe(content []byte, in probe.Input) (probe.Output, error) {
	var out probe.Output
	if err := json.Unmarshal(content, &out); err != nil {
		return out, fmt.Errorf("%w: unreadable output: %w", errProbe, err)
	}
	asked := slices.Concat(in.Required, in.Prohibited)
	if len(out.Results) != len(asked) {
		return out, fmt.Errorf("%w: %d results for %d targets", errProbe, len(out.Results), len(asked))
	}
	for i, t := range asked {
		got := out.Results[i]
		if got.Target.Name != t.Name || got.Target.Kind != t.Kind || got.Target.Address != t.Address ||
			got.Target.Guarantee != t.Guarantee || got.Required != (i < len(in.Required)) {
			return out, fmt.Errorf("%w: a result for another target", errProbe)
		}
	}
	return out, nil
}

// wait blocks until a container is not running.
func (p *Platform) wait(ctx context.Context, id string) (int, error) {
	res, err := p.api.send(ctx, http.MethodPost, "/containers/"+id+"/wait",
		url.Values{"condition": {"not-running"}}, nil, "")
	if err != nil {
		return 0, err
	}
	defer drain(res)
	var out struct {
		StatusCode *int
		Error      *struct{ Message string }
	}
	if err := decode(res.Body, &out); err != nil {
		return 0, err
	}
	if out.StatusCode == nil || (out.Error != nil && out.Error.Message != "") {
		return 0, &EngineError{Op: "wait", Message: "the engine could not wait for the container"}
	}
	return *out.StatusCode, nil
}

// logs copies the output of a container.
func (p *Platform) logs(ctx context.Context, id string, stdout, stderr io.Writer, limit int64) error {
	res, err := p.api.send(ctx, http.MethodGet, "/containers/"+id+"/logs",
		url.Values{"stdout": {"1"}, "stderr": {"1"}}, nil, "")
	if err != nil {
		return err
	}
	defer drain(res)
	return demux(res.Body, stdout, stderr, limit)
}

// relayTargets are what the workload must reach: its relay.
func relayTargets(relay netip.Addr, ports []uint16, dns bool) []probe.Target {
	var targets []probe.Target
	for _, port := range ports {
		targets = append(targets, probe.Target{
			Name: "relay-tcp-" + strconv.Itoa(int(port)), Kind: probe.TCP,
			Address:   netip.AddrPortFrom(relay, port).String(),
			Guarantee: isolation.GatewayReachable,
		})
	}
	if dns {
		targets = append(targets, probe.Target{
			Name: "relay-dns", Kind: probe.DNS, Address: netip.AddrPortFrom(relay, 53).String(),
			Guarantee: isolation.GatewayReachable,
		})
	}
	return targets
}

// fixedTargets are prohibited targets whose meaning does not depend on the
// objects of one workload, so the controls of a preflight hold for them.
func fixedTargets(uplinkGateway netip.Addr) []probe.Target {
	route := func(name, address string, g isolation.Guarantee) probe.Target {
		return probe.Target{Name: name, Kind: probe.Route, Address: address, Guarantee: g}
	}
	targets := []probe.Target{
		route("route-outside-tcp", "192.0.2.1", isolation.NoDirectTCP4),
		route("route-outside-udp", "198.51.100.1", isolation.NoDirectUDP),
		route("route-outside-ipv6", "2001:db8::1", isolation.NoDirectIPv6),
		route("route-metadata", "169.254.169.254", isolation.NoMetadata),
		{Name: "raw-socket", Kind: probe.Raw, Address: "ipv4", Guarantee: isolation.NoRawSockets},
		{Name: "packet-socket", Kind: probe.Packet, Guarantee: isolation.NoRawSockets},
		{Name: "vsock-socket", Kind: probe.Vsock, Guarantee: isolation.NoVsock},
	}
	if uplinkGateway.IsValid() {
		targets = append(targets, route("route-host", uplinkGateway.String(), isolation.NoHost))
	}
	return targets
}

// acknowledged reports whether every required target was reached and the
// gateway answered the query through the relay: the relay answers with a
// server failure when the gateway is away or refuses its token.
func acknowledged(out probe.Output) bool {
	for i := range out.Results {
		r := &out.Results[i]
		if r.Required && (r.Outcome != probe.Reached || (r.Target.Kind == probe.DNS && r.Detail == "response code 2")) {
			return false
		}
	}
	return true
}

// pause waits before trying again.
func (p *Platform) pause(ctx context.Context) error {
	select {
	case <-ctx.Done():
		return fmt.Errorf("docker: %w", ctx.Err())
	case <-p.clock.After(retryPause):
		return nil
	}
}

const retryPause = 250 * 1e6 // 250 milliseconds

// relayAlive starts a relay again that lost its interface, and reports why a
// relay that ended for another reason did.
func (p *Platform) relayAlive(ctx context.Context, s *sandbox) error {
	c, err := p.inspect(ctx, s.relayID)
	if err != nil {
		return err
	}
	switch {
	case c.State.Running:
		return nil
	case c.State.ExitCode == bootstrap.ExitInterfaceLost:
		return p.startContainer(ctx, s.relayID)
	}
	var out bytes.Buffer
	if err := p.logs(ctx, s.relayID, &out, &out, maxProbe); err != nil {
		return err
	}
	return fmt.Errorf("%w with exit code %d: %s", errRelayEnded, c.State.ExitCode, clean(out.String()))
}
