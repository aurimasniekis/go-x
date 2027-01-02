package docker

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/probe"
)

const (
	probeUser = "0:0" // the most that a workload can run as
	maxProbe  = 1 << 20

	// probeTimeout is the time of each attempt in milliseconds. A short one
	// reads a single lost SYN as blocked, and an attempt on a link-local
	// address needs five seconds.
	probeTimeout = 5000
	// probeParallel is how many targets the probe tries at a time.
	probeParallel = 16
)

// probeDeadline is the time to wait for a probe of so many targets: a call of
// the engine, and the time of each group of them that the probe tries at once.
func probeDeadline(call time.Duration, targets int) time.Duration {
	groups := (targets + probeParallel - 1) / probeParallel
	return call + time.Duration(groups)*probeTimeout*time.Millisecond
}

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
	waitCtx, cancel := context.WithTimeout(ctx, probeDeadline(p.callTimeout, len(in.Required)+len(in.Prohibited)))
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
	for i := range asked {
		t, got := &asked[i], &out.Results[i]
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

// follow copies the output of a container until it has ended. The stream alone
// does not say that: an engine that stops ends it too, and the container may
// end before it is asked. So the output is read once more after the end, and
// what the stream did not bring is written.
func (p *Platform) follow(ctx context.Context, id string, stdout, stderr io.Writer, limit int64) error {
	res, err := p.api.send(ctx, http.MethodGet, "/containers/"+id+"/logs",
		url.Values{"follow": {"1"}, "stdout": {"1"}, "stderr": {"1"}}, nil, "")
	if err != nil {
		return err
	}
	// Closed without being read to its end, which may never come.
	defer func() { _ = res.Body.Close() }()
	out, errOut := newTally(stdout), newTally(stderr)
	err = demux(res.Body, out, errOut, limit)
	if ctx.Err() != nil {
		return fmt.Errorf("docker: follow logs: %w", ctx.Err())
	}
	if err != nil {
		return err
	}
	// The engine may end the stream a moment before it says that the container
	// has stopped.
	ran := false
	for attempt := 1; ; attempt++ {
		c, err := p.inspect(ctx, id)
		if err != nil {
			return fmt.Errorf("docker: follow logs: cannot tell whether the output is complete: %w", err)
		}
		if !c.State.Running {
			break
		}
		ran = true
		if attempt == followChecks {
			return fmt.Errorf("%w: the engine ended the output while the workload runs", errStream)
		}
		if err := p.pause(ctx); err != nil {
			return err
		}
	}
	err = p.rest(ctx, id, out, errOut, limit)
	if errors.Is(err, errOtherOutput) {
		// The engine rotated output away. Where the workload was seen running
		// after the stream had ended, what it wrote then cannot be found.
		if ran {
			return fmt.Errorf("%w: the engine ended the output early and no longer has what was read", errStream)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("docker: follow logs: cannot tell whether the output is complete: %w", err)
	}
	return nil
}

// rest writes what the output of a container that has ended holds beyond what
// was written of it. It returns errOtherOutput when that does not begin with
// what was written.
func (p *Platform) rest(ctx context.Context, id string, stdout, stderr *tally, limit int64) error {
	out, errOut := stdout.skip(), stderr.skip()
	err := p.logs(ctx, id, out, errOut, limit)
	if err == nil && (out.left > 0 || errOut.left > 0) {
		err = errOtherOutput
	}
	return err
}

var errOtherOutput = errors.New("docker: the output differs from what was read")

// tally writes through and remembers what was written.
type tally struct {
	w   io.Writer
	n   int64
	sum hash.Hash
}

func newTally(w io.Writer) *tally { return &tally{w: w, sum: sha256.New()} }

func (t *tally) Write(p []byte) (int, error) {
	n, err := t.w.Write(p)
	t.n += int64(n)
	t.sum.Write(p[:n])
	return n, err //nolint:wrapcheck // the caller's writer
}

// skip returns a writer to the same one that leaves out what was written.
func (t *tally) skip() *skipping {
	return &skipping{w: t.w, left: t.n, want: t.sum.Sum(nil), sum: sha256.New()}
}

// skipping takes the first bytes without writing them, and fails if they are
// not those of the tally.
type skipping struct {
	w    io.Writer
	left int64
	want []byte
	sum  hash.Hash
}

func (s *skipping) Write(p []byte) (int, error) {
	skipped := int(min(s.left, int64(len(p))))
	if skipped > 0 {
		s.sum.Write(p[:skipped])
		s.left -= int64(skipped)
		if s.left == 0 && !bytes.Equal(s.sum.Sum(nil), s.want) {
			return 0, errOtherOutput
		}
	}
	if skipped == len(p) {
		return skipped, nil
	}
	n, err := s.w.Write(p[skipped:])
	return skipped + n, err //nolint:wrapcheck // the caller's writer
}

// followChecks is how often follow looks whether a container whose output ended
// still runs.
const followChecks = 4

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
		// An interface with IPv6 has a route to every link-local address;
		// the workload's has none, so that its disable_ipv6 is set.
		route("route-ipv6-link-local", "fe80::1", isolation.NoDirectIPv6),
		{Name: "raw-socket", Kind: probe.Raw, Address: "ipv4", Guarantee: isolation.NoRawSockets},
		{Name: "packet-socket", Kind: probe.Packet, Guarantee: isolation.NoRawSockets},
	}
	if uplinkGateway.IsValid() {
		targets = append(targets, route("route-host", uplinkGateway.String(), isolation.NoHost))
	}
	return targets
}

// interfaceTarget is any interface besides the loopback.
func interfaceTarget() probe.Target {
	return probe.Target{Name: "interface-any", Kind: probe.Interface, Address: "*", Guarantee: isolation.NoDirectTCP4}
}

// vsockTarget tries every way into the kernel that gives a vsock socket. Its
// control has no seccomp filter, since an ordinary container has one.
func vsockTarget() probe.Target {
	return probe.Target{Name: "vsock-any", Kind: probe.VsockAny, Guarantee: isolation.NoVsock}
}

// boundTarget sends from sockets that are tied to an interface, which need no
// route, and reads whether the address was resolved.
func boundTarget(name string, address netip.Addr, port uint16, g isolation.Guarantee) probe.Target {
	return probe.Target{
		Name: "bound-" + name, Kind: probe.BoundUDP,
		Address: netip.AddrPortFrom(address, port).String(), Guarantee: g,
	}
}

// sandboxTargets are the prohibited targets of every probe in the network
// namespace of a workload.
func sandboxTargets(uplinkGateway netip.Addr) []probe.Target {
	return append(fixedTargets(uplinkGateway), vsockTarget())
}

// hostTargets are the sockets tied to an interface that try the host of the
// engine. What they find is a matter of the host, not of one workload, and
// they take the whole time of an attempt when nothing answers: the preflight
// tries them, and what it disproves holds for every workload.
func hostTargets(uplinkGateway netip.Addr) []probe.Target {
	var targets []probe.Target
	if uplinkGateway.IsValid() {
		targets = append(targets, boundTarget("host", uplinkGateway, 9, isolation.NoHost))
	}
	// A metadata address has no control here: it shows a violation when
	// the host holds the address, and nothing otherwise.
	return append(targets, boundTarget("metadata", netip.AddrFrom4([4]byte{169, 254, 169, 254}), 80, isolation.NoMetadata))
}

// keepReached keeps in out what an earlier attempt reached although it must not
// be: the probe cannot tell an address of a bound target a second time, once
// it was resolved.
func keepReached(out *probe.Output, earlier probe.Output) {
	for i := range out.Results {
		if i < len(earlier.Results) && !earlier.Results[i].Required && earlier.Results[i].Outcome == probe.Reached {
			out.Results[i] = earlier.Results[i]
		}
	}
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

// pipeAlive reports why the pipe of a sandbox that has one does not run.
func (p *Platform) pipeAlive(ctx context.Context, s *sandbox) error {
	if s.pipeID == "" {
		return nil
	}
	c, err := p.inspect(ctx, s.pipeID)
	if err != nil {
		return err
	}
	if c.State.Running {
		return nil
	}
	var out bytes.Buffer
	if err := p.logs(ctx, s.pipeID, &out, &out, maxProbe); err != nil {
		return err
	}
	return fmt.Errorf("%w: it ended with exit code %d: %s", errPipe, c.State.ExitCode, clean(out.String()))
}
