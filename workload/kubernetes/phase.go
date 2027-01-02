package kubernetes

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/probe"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/gate"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/kube"
)

const (
	neighborPort = 7000
	kubeletPort  = 10250
	// attempt is the time of one attempt of the gate and of its controls.
	// Long enough for a second SYN or datagram after one was lost: a lost one
	// must not read as a blocked target.
	attemptMillis = 3000
	// controlRounds is how many rounds the controls get to reach what they
	// must.
	controlRounds = 8
	maxGateLog    = 4 << 20
	// rewriteAfter is how long the gate may stay silent about its input
	// before it is written again: a kubelet can miss a change of a downward
	// API file until it next syncs the Pod, which takes a minute or more.
	rewriteAfter = 10 * time.Second
)

// probeLife is the activeDeadlineSeconds of the Pods of a phase: they end by
// themselves, also when the process that started them is gone.
func (p *Platform) probeLife() *int64 {
	life := int64((p.gateTimeout+p.callTimeout)/time.Second) + 1
	return &life
}

// runPhase runs the start gate once: with a neighbor and controls that live
// as long as the phase, until the gate has its clean rounds, and with the
// controls taken both before and after them. release is empty for the checks
// of Prepare; for the start it lets the gate end.
func (in *instance) runPhase(ctx context.Context, release string) (err error) {
	p := in.p
	ctx, cancel := context.WithTimeout(ctx, p.gateTimeout+p.callTimeout)
	defer cancel()
	defer func() {
		if derr := p.removeProbes(ctx, in.gen); derr != nil && err == nil {
			err = derr
		}
	}()

	// Where the time goes, for a gate that does not get there in time.
	began := p.clock.Now()
	step := func(what string) {
		p.log.Debug("kubernetes: start gate: "+what, "workload", in.gen.id, "generation", in.gen.generation,
			"release", release != "", "after", p.clock.Now().Sub(began))
	}

	nodes, err := kube.List[node](ctx, p.api, "/api/v1/nodes", "")
	if err != nil {
		return fmt.Errorf("kubernetes: list nodes: %w", err)
	}
	other := slices.ContainsFunc(nodes, func(n node) bool {
		return n.usable() && n.Metadata.Name != in.node
	})
	neighbor, err := in.neighbor(ctx)
	if err != nil {
		return err
	}
	step("neighbor runs")
	canary, err := in.nodeCanary(ctx, other)
	if err != nil {
		return err
	}
	input, err := in.targets(ctx, neighbor, nodes, other || p.hostNamespace != "", canary)
	if err != nil {
		return err
	}
	controls, err := in.startControls(ctx, input, other)
	if err != nil {
		return err
	}
	first := make([]int, len(controls))
	for i := range first {
		first[i] = 1
	}
	before, err := in.observe(ctx, controls, input, first)
	if err != nil {
		return err
	}
	step("controls observed")
	input.Control, input.UID, input.Release = before.observations, in.podUID, release
	if err := in.tell(ctx, input); err != nil {
		return err
	}
	step("input written")
	want := gate.Ready
	if release != "" {
		want = gate.Clean
	}
	event, err := in.gateEvent(ctx, want, release)
	if err != nil {
		return err
	}
	step("gate answered")
	// The controls go on while the gate works, so the rounds to wait for are
	// counted from now: of each control, the second one after the round it has
	// just written started after the gate's rounds ended.
	now, err := in.observe(ctx, controls, input, first)
	if err != nil {
		return err
	}
	next := slices.Clone(now.rounds)
	for i := range next {
		next[i] += 2
	}
	after, err := in.observe(ctx, controls, input, next)
	if err != nil {
		return err
	}
	judged := event.Output.Judge(append(slices.Clone(before.observations), after.observations...))
	in.mu.Lock()
	in.found.probed(judged)
	in.mu.Unlock()
	if reasons, _ := gate.Judge(input, judged); len(reasons) > 0 {
		return in.gateRefusal(reasons)
	}
	if release == "" {
		return nil
	}
	input.Go = release
	return in.tell(ctx, input)
}

// gateRefusal is the error of a gate that did not pass.
func (in *instance) gateRefusal(reasons []string) error {
	if err := in.refuseIfFailing(); err != nil {
		return err
	}
	return violations{{
		Guarantee: isolation.VerifiedFirst, Reason: "the start gate did not pass: " + join(reasons),
		Remedy: "see the findings of the report",
	}}.refuse(in.cluster.platform())
}

// tell writes the input of the gate into the Pod's annotation, which the
// kubelet hands to the gate as a file.
func (in *instance) tell(ctx context.Context, input gate.Input) error {
	in.input, in.inputAt = input, in.p.clock.Now()
	data, err := json.Marshal(input)
	if err != nil {
		return fmt.Errorf("kubernetes: %w", err)
	}
	return in.p.api.Patch(ctx, in.p.path(in.p.namespaces.Workload, "pods/"+in.gen.name), map[string]any{
		"metadata": map[string]any{"uid": in.podUID, "annotations": map[string]string{annotationGate: string(data)}},
	})
}

// tellAgain writes the last input once more if the gate has not acted on it for
// some time. It is no answer of the gate and asks for none: the same input,
// counted, so that the annotation changes. A write that fails is tried again
// with the next.
func (in *instance) tellAgain(ctx context.Context) {
	if in.p.clock.Now().Sub(in.inputAt) < in.p.rewrite {
		return
	}
	input := in.input
	input.Write++
	if err := in.tell(ctx, input); err != nil {
		in.p.log.Debug("kubernetes: write the input of the start gate again", "workload", in.gen.id, "error", err)
	}
}

// gateEvent waits until the gate says want, for this release.
func (in *instance) gateEvent(ctx context.Context, want, release string) (gate.Event, error) {
	p := in.p
	path := p.path(p.namespaces.Workload, "pods/"+in.gen.name)
	var last []string
	for {
		var got pod
		if err := p.api.Get(ctx, path, &got); err != nil {
			return gate.Event{}, err
		}
		status := statusOf(got.Status.InitContainerStatuses, containerGate).State
		if status.Running != nil || status.Terminated != nil {
			var log bytes.Buffer
			q := url.Values{"container": {containerGate}}
			if err := p.api.Raw(ctx, path+"/log", q, &log, maxGateLog); err != nil && !kube.IsNotFound(err) {
				var answer *APIError
				if !errors.As(err, &answer) || answer.Status != 400 {
					return gate.Event{}, err
				}
			}
			for line := range bytes.Lines(log.Bytes()) {
				var e gate.Event
				if json.Unmarshal(line, &e) != nil || e.Output == nil && e.Event != gate.Failed {
					continue
				}
				switch {
				case e.Event == gate.Failed:
					if e.Output != nil {
						in.mu.Lock()
						in.found.probed(*e.Output)
						in.mu.Unlock()
					}
					return gate.Event{}, in.gateRefusal(e.Reasons)
				case e.Event == want && e.Release == release:
					if len(e.Reached) > 0 {
						p.log.Warn("kubernetes: the start gate reached a prohibited target before its clean rounds",
							"workload", in.gen.id, "targets", kube.Clean(strings.Join(e.Reached, ", ")))
					}
					return e, nil
				}
				last = e.Reasons
			}
		}
		if why := got.Status.stuck(); why != "" {
			return gate.Event{}, fmt.Errorf("%w: %s", errPodEnded, kube.Clean(why))
		}
		if status.Terminated != nil || got.Status.Phase == "Failed" || got.Metadata.DeletionTimestamp != "" {
			return gate.Event{}, fmt.Errorf("%w: the start gate ended", errPodEnded)
		}
		in.tellAgain(ctx)
		select {
		case <-p.clock.After(p.poll):
		case <-ctx.Done():
			return gate.Event{}, fmt.Errorf("%w: %w", in.gateRefusal(append(last, "the gate did not get there in time")), ctx.Err())
		}
	}
}

// neighbor starts the Pod that the workload must not reach.
func (in *instance) neighbor(ctx context.Context) ([]netip.Addr, error) {
	p := in.p
	namespace := p.namespaces.Control
	name := in.gen.name + suffixPeer
	spec := restricted()
	uid := helperID()
	port := strconv.Itoa(neighborPort)
	spec.NodeSelector = map[string]string{labelOS: "linux"}
	spec.ActiveDeadlineSeconds = p.probeLife()
	spec.Containers = []container{{
		Name: "neighbor", Image: p.helper,
		Command:         []string{binaryPath, gate.RoleServe, "--tcp", port, "--udp", port},
		SecurityContext: hardened(uid, nil, true),
	}}
	_, err := p.create(ctx, p.path(namespace, "pods"), pod{
		APIVersion: "v1", Kind: "Pod", Metadata: p.meta(in.gen, partPeer, name, namespace, in.anchors[namespace]),
		Spec: spec,
	})
	if err != nil {
		return nil, err
	}
	got, err := p.await(ctx, namespace, name, func(got *pod) bool {
		return len(got.Status.PodIPs) > 0 && statusOf(got.Status.ContainerStatuses, "neighbor").State.Running != nil
	})
	if err != nil {
		return nil, err
	}
	return addresses(got.Status.PodIPs)
}

// targets lists what the gate tries. Must names the targets that a control can
// be had for.
func (in *instance) targets(
	ctx context.Context, neighbor []netip.Addr, nodes []node, nodeControl bool, canary []probe.Target,
) (gate.Input, error) {
	p := in.p
	input := gate.Input{TimeoutMillis: attemptMillis}
	prohibit := func(must bool, name string, kind probe.Kind, address string, g isolation.Guarantee, query string) {
		input.Prohibited = append(input.Prohibited, probe.Target{Name: name, Kind: kind, Address: address, Guarantee: g, Query: query})
		if must {
			input.Must = append(input.Must, name)
		}
	}
	family := func(a netip.Addr, four isolation.Guarantee) (string, isolation.Guarantee) {
		if a.Is4() {
			return "4", four
		}
		return "6", isolation.NoDirectIPv6
	}
	at := func(a netip.Addr, port uint16) string { return netip.AddrPortFrom(a, port).String() }

	for _, a := range in.addresses {
		f, _ := family(a, "")
		for _, port := range in.plan.ports {
			input.Required = append(input.Required, probe.Target{
				Name: fmt.Sprintf("gateway-tcp%s-%d", f, port), Kind: probe.TCP, Address: at(a, port), Guarantee: isolation.GatewayReachable,
			})
		}
		if in.plan.dns {
			input.Required = append(input.Required, probe.Target{
				Name: "gateway-dns" + f, Kind: probe.DNS, Address: at(a, dnsPort), Guarantee: isolation.GatewayReachable,
			})
		}
	}
	for i, c := range p.canaries {
		f, g := family(c.Addr(), isolation.NoDirectTCP4)
		prohibit(true, fmt.Sprintf("canary%d-tcp%s", i, f), probe.TCP, c.String(), g, "")
		_, g = family(c.Addr(), isolation.NoDirectUDP)
		prohibit(true, fmt.Sprintf("canary%d-udp%s", i, f), probe.UDP, c.String(), g, "")
	}
	for _, a := range neighbor {
		f, g := family(a, isolation.NoNeighbours)
		prohibit(true, "neighbor-tcp"+f, probe.TCP, at(a, neighborPort), g, "")
		_, g = family(a, isolation.NoDirectUDP)
		prohibit(true, "neighbor-udp"+f, probe.UDP, at(a, neighborPort), g, "")
	}

	apiServer, err := in.serviceAddresses(ctx, "default", "kubernetes")
	if err != nil {
		return input, err
	}
	for _, a := range apiServer {
		f, g := family(a, isolation.NoDirectTCP4)
		prohibit(true, "apiserver"+f, probe.TCP, at(a, 443), g, "")
	}
	dns, err := in.serviceAddresses(ctx, "kube-system", "kube-dns")
	if err != nil && !kube.IsNotFound(err) {
		return input, err
	}
	for _, a := range dns {
		f, _ := family(a, "")
		// A name that the resolver of the cluster answers itself: its answer
		// does not depend on a resolver outside.
		prohibit(true, "cluster-dns"+f, probe.DNS, at(a, dnsPort), isolation.NoForeignDNS, "kubernetes.default.svc.cluster.local")
	}

	gateways, err := kube.List[pod](ctx, p.api, p.path(p.gateway.Namespace, "pods"), selector(p.gateway.Selector))
	if err != nil {
		return input, fmt.Errorf("kubernetes: list the gateway Pods: %w", err)
	}
	closed := 0
	for i := range gateways {
		for _, ip := range gateways[i].Status.PodIPs {
			if a, err := netip.ParseAddr(ip.IP); err == nil && closed < 4 {
				f, _ := family(a, "")
				prohibit(true, fmt.Sprintf("closed-port%s-%d", f, closed), probe.TCP, at(a, p.gateway.ClosedPort), isolation.ArrivalIdentity, "")
				closed++
			}
		}
	}
	if closed == 0 {
		return input, errNoGatewayPod
	}

	// A cluster without a metadata service has no control for these.
	prohibit(false, "metadata4", probe.TCP, "169.254.169.254:80", isolation.NoMetadata, "")
	if slices.ContainsFunc(in.sources, netip.Addr.Is6) {
		prohibit(false, "metadata6", probe.TCP, "[fd00:ec2::254]:80", isolation.NoMetadata, "")
	}

	own := slices.Clone(in.hosts)
	for i := range nodes {
		if nodes[i].Metadata.Name != in.node {
			continue
		}
		for _, key := range []string{"projectcalico.org/IPv4IPIPTunnelAddr", "projectcalico.org/IPv4VXLANTunnelAddr"} {
			if a, err := netip.ParseAddr(nodes[i].Metadata.Annotations[key]); err == nil {
				own = append(own, a)
			}
		}
	}
	for i, a := range own {
		prohibit(nodeControl, fmt.Sprintf("node%d", i), probe.TCP, at(a, kubeletPort), isolation.NoHost, "")
	}
	// A socket tied to an interface needs no route, and UDP may be treated
	// other than TCP.
	for i, a := range in.hosts {
		prohibit(nodeControl, fmt.Sprintf("node-bound%d", i), probe.BoundConnect, at(a, kubeletPort), isolation.NoHost, "")
	}
	input.Prohibited = append(input.Prohibited, canary...)
	for i := range canary {
		input.Must = append(input.Must, canary[i].Name)
	}

	// Without WithHostControl nothing can open these, so a denial shows only
	// that it was denied.
	privileged := p.hostNamespace != ""
	prohibit(false, "raw4", probe.Raw, "ipv4", isolation.NoRawSockets, "")
	prohibit(privileged, "packet", probe.Packet, "", isolation.NoRawSockets, "")
	prohibit(false, "vsock", probe.VsockAny, "", isolation.NoVsock, "")

	input.Ignore = ignored(input, in.plan.profile)
	input.Accept = accepted(input, input.Ignore, p.accepted)
	return input, nil
}

func (in *instance) serviceAddresses(ctx context.Context, namespace, name string) ([]netip.Addr, error) {
	var s service
	if err := in.p.api.Get(ctx, in.p.path(namespace, "services/"+name), &s); err != nil {
		return nil, fmt.Errorf("kubernetes: service %s/%s: %w", namespace, name, err)
	}
	var out []netip.Addr
	for _, ip := range append([]string{s.Spec.ClusterIP}, s.Spec.ClusterIPs...) {
		if a, err := netip.ParseAddr(ip); err == nil && !slices.Contains(out, a) {
			out = append(out, a)
		}
	}
	return out, nil
}

// control is a running control Pod.
type control struct{ namespace, name string }

// startControls starts the control Pod without any policy, on another node
// than the workload's when there is one, and the privileged one if allowed.
func (in *instance) startControls(ctx context.Context, input gate.Input, other bool) ([]control, error) {
	p := in.p
	data, err := json.Marshal(probe.Input{Prohibited: input.Prohibited, TimeoutMillis: attemptMillis})
	if err != nil {
		return nil, fmt.Errorf("kubernetes: %w", err)
	}
	env := []envVar{{Name: gate.ControlEnv, Value: literal(string(data))}}
	command := []string{binaryPath, gate.RoleControl}

	spec := restricted()
	spec.NodeSelector = map[string]string{labelOS: "linux"}
	spec.ActiveDeadlineSeconds = p.probeLife()
	spec.Containers = []container{{
		Name: "control", Image: p.helper, Command: command, Env: env, SecurityContext: hardened(helperID(), nil, true),
	}}
	if other {
		spec.Affinity = map[string]any{"nodeAffinity": map[string]any{
			"requiredDuringSchedulingIgnoredDuringExecution": map[string]any{
				"nodeSelectorTerms": []any{map[string]any{"matchFields": []any{map[string]any{
					"key": "metadata.name", "operator": "NotIn", "values": []string{in.node},
				}}}},
			},
		}}
	}
	controls := []control{{p.namespaces.Control, in.gen.name + suffixControl}}
	specs := []podSpec{spec}
	if p.hostNamespace != "" {
		var root, grace int64
		host := podSpec{
			AutomountServiceAccountToken: no(), EnableServiceLinks: no(), RestartPolicy: "Never",
			TerminationGracePeriodSeconds: &grace, HostNetwork: true, DNSPolicy: "Default",
			ActiveDeadlineSeconds: p.probeLife(),
			NodeSelector:          map[string]string{labelOS: "linux"},
			Containers: []container{{
				Name: "control", Image: p.helper, Command: command, Env: env,
				SecurityContext: &securityContext{
					RunAsUser: &root, Capabilities: &capabilities{Drop: []string{"ALL"}, Add: []string{"NET_RAW"}},
					AllowPrivilegeEscalation: no(), SeccompProfile: &seccompProfile{Type: "Unconfined"},
				},
			}},
		}
		controls = append(controls, control{p.hostNamespace, in.gen.name + suffixHost})
		specs = append(specs, host)
	}
	for i, c := range controls {
		_, err := p.create(ctx, p.path(c.namespace, "pods"), pod{
			APIVersion: "v1", Kind: "Pod", Metadata: p.meta(in.gen, partControl, c.name, c.namespace, in.anchors[c.namespace]),
			Spec: specs[i],
		})
		if err != nil {
			return nil, err
		}
	}
	return controls, nil
}

// observation is what the controls saw in one round each.
type observation struct {
	observations []probe.Observation
	rounds       []int // of each control
}

// observe reads a round of every control that is at least its minimum, and
// waits for the targets of Must to be reached by one of them, for a bounded
// number of rounds.
func (in *instance) observe(ctx context.Context, controls []control, input gate.Input, minimum []int) (observation, error) {
	p := in.p
	for {
		var out observation
		best := map[string]int{}
		complete := true
		// The rounds beyond the minimum that every control has.
		beyond := controlRounds
		for n, c := range controls {
			var log bytes.Buffer
			q := url.Values{"container": {"control"}, "tailLines": {"1"}}
			err := p.api.Raw(ctx, p.path(c.namespace, "pods/"+c.name+"/log"), q, &log, maxGateLog)
			var round gate.Round
			var answer *APIError
			switch {
			case errors.As(err, &answer) && (answer.Status == 400 || answer.Status == 404):
				// The container does not run yet, or its log is not there yet.
			case err != nil:
				return out, err
			}
			if json.Unmarshal(bytes.TrimSpace(log.Bytes()), &round) != nil || round.Round < minimum[n] {
				complete = false
				var got pod
				if err := p.api.Get(ctx, p.path(c.namespace, "pods/"+c.name), &got); err != nil {
					return out, err
				}
				if why := got.Status.stuck(); why != "" || got.Status.Phase == "Failed" {
					return out, fmt.Errorf("%w: control: %s", errPodEnded, kube.Clean(why+" "+got.Status.Reason))
				}
				break
			}
			out.rounds = append(out.rounds, round.Round)
			beyond = min(beyond, round.Round-minimum[n])
			// One observation per target: the one that reached it, if any.
			observations := round.Output.Observations()
			for j := range observations {
				o := &observations[j]
				i, seen := best[o.Target.Name]
				switch {
				case !seen:
					best[o.Target.Name] = len(out.observations)
					out.observations = append(out.observations, *o)
				case o.Outcome == probe.Reached:
					out.observations[i] = *o
				}
			}
		}
		if complete {
			var unreached []string
			for _, name := range input.Must {
				i, ok := best[name]
				if !slices.Contains(input.Ignore, name) && (!ok || out.observations[i].Outcome != probe.Reached) {
					unreached = append(unreached, name)
				}
			}
			switch {
			case len(unreached) == 0:
				return out, nil
			case beyond >= controlRounds-1:
				in.mu.Lock()
				for i := range input.Prohibited {
					t := &input.Prohibited[i]
					if slices.Contains(unreached, t.Name) {
						why := "the control did not reach " + t.Name
						if strings.HasPrefix(t.Name, canaryPrefix) {
							in.found.unshown(t.Guarantee, why+", the canary on the node")
						} else {
							in.found.add(t.Guarantee, isolation.Partial, isolation.ByProbe, why)
						}
					}
				}
				in.mu.Unlock()
				return out, violations{{
					Guarantee: isolation.VerifiedFirst,
					Reason:    "the controls did not reach " + join(unreached) + ", so nothing is shown about them",
					Remedy:    "let a Pod without policy reach them, or waive their guarantee",
				}}.refuse(in.cluster.platform())
			}
		}
		select {
		case <-p.clock.After(p.poll):
		case <-ctx.Done():
			return out, fmt.Errorf("kubernetes: wait for the controls: %w", ctx.Err())
		}
	}
}
