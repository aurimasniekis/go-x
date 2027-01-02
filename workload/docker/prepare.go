package docker

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"net/http"
	"net/netip"
	"path"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/probe"
)

// maxPorts is how many ports a launch can have.
const maxPorts = 64

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidLaunch, clean(fmt.Sprintf(format, args...)))
}

// checkLaunch checks what can be checked before the engine is asked, and
// returns the ports of a workload that has a network.
func (p *Platform) checkLaunch(l isolation.Launch, mode netMode) ([]uint16, error) {
	if l.ID == "" || len(l.ID) > 256 || strings.ContainsRune(l.ID, 0) || l.Generation < 0 {
		return nil, invalid("the ID has to be 1 to 256 bytes and the generation not negative")
	}
	// The API is JSON, which would change what is not UTF-8.
	if !validText(l) {
		return nil, invalid("the ID, environment, command, directory, user and paths have to be UTF-8")
	}
	if _, err := imagePath(l.Image); err != nil {
		return nil, err
	}
	for name, value := range l.Env {
		if name == "" || strings.ContainsAny(name, "=\x00") || strings.ContainsRune(value, 0) {
			return nil, invalid("environment variable %q", name)
		}
	}
	for _, a := range slices.Concat(l.Wrap, l.Command) {
		if strings.ContainsRune(a, 0) {
			return nil, invalid("the command holds a zero byte")
		}
	}
	seen := map[string]bool{}
	for _, in := range l.Inject {
		switch {
		case !path.IsAbs(in.Path) || path.Clean(in.Path) != in.Path || in.Path == "/" || strings.ContainsRune(in.Path, 0):
			return nil, invalid("injection path %q is not a clean absolute file path", in.Path)
		case seen[in.Path]:
			return nil, invalid("two injections at %q", in.Path)
		case in.Mode&^fs.ModePerm != 0 || in.Open == nil:
			return nil, invalid("injection %q needs an Open and permission bits only", in.Path)
		case in.Copy && l.ReadOnly:
			return nil, invalid("injection %q is copied into a root that is read-only", in.Path)
		}
		seen[in.Path] = true
	}
	if l.Ports != nil && len(l.Ports) == 0 {
		return nil, invalid("an empty list of ports: leave it nil for 80 and 443, or use PrepareNoNetwork")
	}
	if mode == noNetwork {
		if len(l.Ports) > 0 || l.DNS || l.Subnet != (netip.Prefix{}) || l.GatewayToken != nil {
			return nil, invalid("a workload without a network has no ports, DNS, subnet or gateway token")
		}
		return nil, nil
	}
	ports := slices.Clone(l.Ports)
	if len(ports) == 0 {
		ports = []uint16{80, 443}
	}
	slices.Sort(ports)
	if len(ports) > maxPorts || ports[0] == 0 || slices.Contains(ports, 53) || len(slices.Compact(slices.Clone(ports))) != len(ports) {
		return nil, invalid("ports have to be unique, not 0 or 53, and at most %d", maxPorts)
	}
	if p.socketRelay && l.Subnet != (netip.Prefix{}) {
		return nil, invalid("a workload of WithSocketRelay has no network, so no subnet")
	}
	if s := l.Subnet; s != (netip.Prefix{}) &&
		(!s.IsValid() || !s.Addr().Is4() || s.Bits() > 29 || s.Contains(p.gateway.Address.Addr().Unmap())) {
		return nil, invalid("the subnet has to be IPv4, /29 or larger, without the gateway")
	}
	if l.GatewayToken == nil {
		return nil, fmt.Errorf("%w: Launch.GatewayToken is nil", ErrGatewayToken)
	}
	return ports, nil
}

func validText(l isolation.Launch) bool {
	text := slices.Concat([]string{l.ID, l.Image, l.WorkDir, l.User}, l.Wrap, l.Command)
	for name, value := range l.Env {
		text = append(text, name, value)
	}
	for _, in := range l.Inject {
		text = append(text, in.Path)
	}
	return !slices.ContainsFunc(text, func(s string) bool { return !utf8.ValidString(s) })
}

// plan reads the image and puts the workload's container together.
func (p *Platform) plan(ctx context.Context, l isolation.Launch, ports []uint16) (plan, error) {
	img, err := p.image(ctx, l.Image)
	if err != nil {
		return plan{}, err
	}
	command := l.Command
	if command == nil {
		command = slices.Concat(img.Config.Entrypoint, img.Config.Cmd)
	}
	argv := slices.Concat(l.Wrap, command)
	if len(argv) == 0 || argv[0] == "" {
		return plan{}, invalid("neither the launch nor the image says what to run")
	}
	var env []string
	for _, name := range slices.Sorted(maps.Keys(l.Env)) {
		env = append(env, name+"="+l.Env[name])
	}
	return plan{
		image: img.ID, volumes: img.Config.Volumes,
		target: isolation.Target{OS: img.Os, Arch: img.Architecture, Variant: img.Variant},
		argv:   argv, env: env, workDir: l.WorkDir, user: l.User, readOnly: l.ReadOnly,
		runsAs: cmp.Or(l.User, img.Config.User),
		inject: l.Inject, ports: ports, subnet: l.Subnet.Masked(),
	}, nil
}

// PrepareNoNetwork is [Platform.Prepare] for a workload without a network: it
// reaches nothing, not even the gateway, which need not run. It creates a
// holder in network mode none, a volume if something is mounted, and the
// workload's container in the holder's namespace; no network, no relay and no
// token. It reads them back and probes from the holder's namespace.
//
// It returns the errors that Prepare does, without those of the token.
// [ErrInvalidLaunch] also reports a launch with Ports, DNS, Subnet or
// GatewayToken. The report of the instance has NoNetwork set, no finding of the
// gateway, and needs no waiver of network.no_host.
//
// The engine does not refuse to attach a network to such a workload: see
// [Platform.ValidateNoNetwork].
func (p *Platform) PrepareNoNetwork(ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
	return p.prepareIn(ctx, l, noNetwork)
}

// Prepare creates the network, the relay, the holder and the container of a
// workload, reads them back and probes from the workload's own network
// namespace, which the container has no process in yet. It waits until the
// gateway has answered a DNS query that the relay sent with the token: the
// gateway has to serve the DNS service also when Launch.DNS is false, in which
// case the relay is started again without DNS afterwards.
//
// It returns an [*isolation.RefusedError] when a check does not pass
// l.Profile or an attempt reached what must not be (see [WithAcceptReached]),
// [ErrExists], [ErrInvalidLaunch], [ErrGatewayToken] or an
// [*EngineError]. A Prepare that fails removes what it created, and nothing
// else. It does not wait for Launch.GatewayToken or Injection.Open, or for a
// body that they give, beyond ctx and the call timeout; a panic of theirs is
// an error.
func (p *Platform) Prepare(ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
	return p.prepareIn(ctx, l, p.gatewayMode())
}

// prepareIn is Prepare in the mode of the method that was called.
func (p *Platform) prepareIn(ctx context.Context, l isolation.Launch, mode netMode) (isolation.Instance, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("docker: prepare: %w", err)
	}
	ports, err := p.checkLaunch(l, mode)
	if err != nil {
		return nil, err
	}
	key := workload{id: l.ID, generation: l.Generation}
	p.mu.Lock()
	taken := p.taken[key]
	p.taken[key] = true
	p.mu.Unlock()
	if taken {
		return nil, fmt.Errorf("%w: generation %d", ErrExists, l.Generation)
	}
	// Released also when code of the caller unwinds this goroutine.
	prepared := false
	defer func() {
		if !prepared {
			p.release(key)
		}
	}()
	in, err := p.prepare(ctx, l, mode, ports, key)
	if err != nil {
		return nil, err
	}
	prepared = true
	return in, nil
}

func (p *Platform) release(key workload) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.taken, key)
}

func (p *Platform) prepare(
	ctx context.Context, l isolation.Launch, mode netMode, ports []uint16, key workload,
) (_ *instance, err error) {
	pf, err := p.preflight(ctx, mode, true)
	if err != nil {
		return nil, err
	}
	// What the engine cannot give is refused before anything is created.
	if err := p.check(p.reportOf(pf, pf.findings, l.Profile), pf.findings, l.Profile, mode); err != nil {
		return nil, fmt.Errorf("docker: preflight: %w", err)
	}
	set := p.objects(key)
	existing, err := p.list(ctx, map[string]string{
		labelID: key.id, labelGeneration: set.labels[labelGeneration],
	})
	if err != nil {
		return nil, err
	}
	if len(existing) > 0 {
		return nil, fmt.Errorf("%w: generation %d, on the engine", ErrExists, l.Generation)
	}
	w, err := p.plan(ctx, l, ports)
	if err != nil {
		return nil, err
	}
	var token []byte
	var expires time.Time
	if mode != noNetwork {
		if token, expires, err = p.token(ctx, l.GatewayToken); err != nil {
			return nil, err
		}
	}

	s := &sandbox{set: set, mode: mode}
	in := newInstance(p, key, s, pf, ports) //nolint:contextcheck // the instance outlives the context of Prepare
	// What this call made is removed unless it returns the instance; it does
	// not depend on err, which a panic leaves unset.
	prepared := false
	defer func() {
		if prepared {
			return
		}
		in.end()
		in.endStop()
		err = errors.Join(err, p.remove(ctx, set))
		in.drain()
	}()
	if err := p.build(ctx, pf, s, w, token); err != nil {
		return nil, err
	}
	out, err := in.check(ctx)
	if err != nil {
		return nil, err
	}
	if mode != noNetwork && !l.DNS {
		if err := p.withoutDNS(ctx, s, ports); err != nil {
			return nil, err
		}
		in.dns = false
		if out, err = in.check(ctx); err != nil {
			return nil, err
		}
	}

	// Watch first, then read back, so that no change falls between them.
	if err := in.watch(); err != nil {
		return nil, err
	}
	v, offline, err := p.readBack(ctx, s, unstarted)
	if err != nil {
		return nil, err
	}
	if err := v.refuse(pf.engine.String()); err != nil {
		return nil, err
	}
	f := findings{}
	p.configured(f, pf.engine, mode)
	f.probed(out)
	// What the preflight disproved on this engine stays disproved, also when
	// the profile waives it.
	f.worsen(pf.findings)
	in.report = p.reportOf(pf, f, l.Profile)
	in.report.NoNetwork = offline
	if err := p.check(in.report, f, l.Profile, mode); err != nil {
		return nil, fmt.Errorf("docker: prepare: %w", err)
	}
	// What was reached and is still here has been accepted.
	for _, g := range isolation.Guarantees() {
		if told := f.told(g); told != "" {
			p.log.Warn("docker: an accepted attempt reached what a guarantee forbids",
				"workload", l.ID, "generation", l.Generation, "guarantee", g, "detail", clean(told))
		}
	}
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("docker: prepare: %w", err)
	}
	if !expires.IsZero() {
		in.work(func(ctx context.Context) { in.renew(ctx, l.GatewayToken, expires) })
	}
	prepared = true
	return in, nil
}

// withoutDNS starts the relay again without DNS.
func (p *Platform) withoutDNS(ctx context.Context, s *sandbox, ports []uint16) error {
	files, err := p.relayFiles(s, ports, false)
	if err != nil {
		return err
	}
	err = p.api.mutate(ctx, http.MethodPost, "/containers/"+s.relayID+"/stop", nil, nil, nil)
	if err != nil {
		return err
	}
	if err := p.putFiles(ctx, s.filesID, "/relay", map[string][]byte{
		bootstrap.RelayConfigFile: files[bootstrap.RelayConfigFile],
	}); err != nil {
		return err
	}
	return p.startContainer(ctx, s.relayID)
}

// check probes from the workload's network namespace and judges the probe
// against the controls of the preflight. With a relay it probes until that is
// accepted.
func (in *instance) check(ctx context.Context) (probe.Output, error) {
	shared := in.p.hardened(in.pf.limits)
	shared.NetworkMode = "container:" + in.box.holderID
	r := probeRun{set: in.box.set, helper: in.pf.helper, host: shared}
	if in.box.mode == noNetwork {
		// The targets that the preflight tried; there is nothing to wait for.
		// The input is mounted where there is a volume for it.
		if in.box.filesVolume != "" {
			r.box = in.box
		}
		out, err := in.p.runProbe(ctx, r, probe.Input{Prohibited: in.pf.prohibited})
		if err != nil {
			return out, err
		}
		return out.Judge(in.pf.control), nil
	}
	input := probe.Input{
		Required:   relayTargets(in.box.relayIP, in.ports, in.dns),
		Prohibited: sandboxTargets(in.pf.hostAddress),
	}
	// Without an interface there is nothing to wait for behind any target, and
	// network.no_host rests on the ones that are tied to an interface.
	if in.box.mode == viaSocket {
		input.Prohibited = in.pf.prohibited
	}
	out, err := in.p.probeUntil(ctx, in.box, r, input, acknowledged)
	if err != nil {
		return out, err
	}
	if !acknowledged(out) {
		return out, &isolation.RefusedError{Platform: in.pf.engine.String(), Problems: []isolation.Problem{{
			Guarantee: isolation.GatewayReachable,
			Reason:    "the gateway did not answer through the relay",
			Remedy:    "check that the containers of the engine reach the gateway, that it accepts the token and serves DNS",
		}}}
	}
	return out.Judge(in.pf.control), nil
}
