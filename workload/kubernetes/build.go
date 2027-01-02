package kubernetes

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"slices"
	"strconv"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/gate"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/kube"
)

func (p *Platform) path(namespace, resource string) string {
	return "/api/v1/namespaces/" + namespace + "/" + resource
}

// prepare builds and checks one generation. On an error nothing of it is left;
// the report then says what was found, as far as the checks got.
func (p *Platform) prepare(ctx context.Context, l isolation.Launch, validation bool) (*instance, isolation.Report, error) {
	if err := ctx.Err(); err != nil {
		return nil, isolation.Report{}, fmt.Errorf("kubernetes: prepare: %w", err)
	}
	w, err := p.plan(ctx, l)
	if err != nil {
		return nil, isolation.Report{}, err
	}
	c, err := p.read(ctx)
	if err != nil {
		return nil, isolation.Report{}, err
	}
	if report, err := p.refuseEarly(c, w.profile); err != nil {
		return nil, report, err
	}
	g := generation{id: l.ID, generation: l.Generation, nonce: random()}
	if validation {
		g.name = p.prefix + "-v" + random()[:15]
	} else {
		g.name = nameOf(p.prefix, g.id, g.generation)
	}
	if !p.claim(g.name) {
		return nil, isolation.Report{}, ErrExists
	}
	in := p.newInstance(g, w, c) //nolint:contextcheck // the instance outlives the call
	if err := in.build(ctx); err != nil {
		report := in.Report()
		if derr := in.discard(ctx, killGrace); derr != nil {
			err = fmt.Errorf("%w; cleanup: %w", err, derr)
		}
		// What is left waits for Sweep, which spares what is claimed.
		p.release(g.name)
		return nil, report, err
	}
	in.watchStart()
	report := in.Report()
	return in, report, nil
}

// create posts one object and returns its UID.
func (p *Platform) create(ctx context.Context, path string, body any) (objectMeta, error) {
	var got object
	if err := p.api.Create(ctx, path, body, &got); err != nil {
		return objectMeta{}, err
	}
	return got.Metadata, nil
}

// anchor creates the ConfigMap that owns the other objects of a generation in
// a namespace.
func (p *Platform) anchor(ctx context.Context, g generation, namespace string) (Owner, error) {
	m, err := p.create(ctx, p.path(namespace, "configmaps"), configMap{
		APIVersion: "v1", Kind: "ConfigMap", Metadata: p.meta(g, partAnchor, g.name, namespace, Owner{}),
	})
	if kube.IsExists(err) {
		return Owner{}, fmt.Errorf("%w: %w", ErrExists, err)
	}
	if err != nil {
		return Owner{}, err
	}
	return Owner{APIVersion: "v1", Kind: "ConfigMap", Name: g.name, UID: m.UID}, nil
}

// namespaces are the namespaces that hold objects of generations.
func (p *Platform) allNamespaces() []string {
	list := []string{p.gateway.Namespace, p.namespaces.Workload, p.namespaces.Control}
	if p.hostNamespace != "" {
		list = append(list, p.hostNamespace)
	}
	slices.Sort(list)
	return slices.Compact(list)
}

func (in *instance) build(ctx context.Context) error {
	p := in.p
	var gwNamespace objectMeta
	for _, n := range []string{p.gateway.Namespace, p.namespaces.Workload, p.namespaces.Control} {
		// Whoever has the platform's account can create Pods in both: neither
		// may admit a privileged one.
		m, err := p.namespace(ctx, n, n != p.gateway.Namespace)
		if err != nil {
			return err
		}
		if n == p.gateway.Namespace {
			gwNamespace = m
		}
	}
	if err := p.network.Baseline(ctx, p.namespaces.Workload); err != nil {
		return in.unshown(fmt.Errorf("kubernetes: default deny: %w", err))
	}
	// The anchor in the workload namespace comes first: whoever has it has the
	// generation.
	anchors := map[string]Owner{}
	first := p.namespaces.Workload
	for _, n := range append([]string{first}, slices.DeleteFunc(p.allNamespaces(), func(n string) bool { return n == first })...) {
		owner, err := p.anchor(ctx, in.gen, n)
		if err != nil {
			return err
		}
		anchors[n] = owner
	}
	in.anchors = anchors

	if err := in.service(ctx, Owner{APIVersion: "v1", Kind: "Namespace", Name: gwNamespace.Name, UID: gwNamespace.UID}); err != nil {
		return err
	}
	in.told = true
	if err := p.caller(ctx, "attach", func(ctx context.Context) error {
		return p.gateway.Controller.Attach(ctx, in.attachment(nil))
	}); err != nil {
		return err
	}
	if err := p.network.Apply(ctx, in.rules); err != nil {
		return fmt.Errorf("kubernetes: policy: %w", err)
	}
	if p.guardGateway {
		control := Peer{Namespace: p.namespaces.Control, TCP: []uint16{p.gateway.ClosedPort}}
		if err := p.network.Guard(ctx, in.rules, control); err != nil {
			return fmt.Errorf("kubernetes: ingress policy of the gateway: %w", err)
		}
	}
	// A policy that is missing or too wide refuses before there is a Pod.
	if err := in.checkPolicies(ctx); err != nil {
		return err
	}
	if err := in.createPod(ctx); err != nil {
		return err
	}
	if err := in.runPhase(ctx, ""); err != nil {
		return err
	}
	if err := in.verify(ctx); err != nil {
		return err
	}
	return in.judge()
}

// judge refuses when what has been found does not pass the profile.
func (in *instance) judge() error {
	// Check passes what is waived, whatever was seen.
	if err := in.refuseIfFailing(); err != nil {
		return err
	}
	if err := in.Report().Check(in.plan.profile); err != nil {
		return fmt.Errorf("kubernetes: %w", err)
	}
	return nil
}

// reserve takes one target port. The ConfigMap that names it is the
// reservation: creating it is atomic, and it stays until the gateway holds no
// connection on the port and the Pod is gone, whatever happens to this
// process.
func (p *Platform) reserve(ctx context.Context, g generation, owner Owner) (uint16, error) {
	first, last := int(p.gateway.FirstPort), int(p.gateway.LastPort)
	n := last - first + 1
	for range n {
		p.mu.Lock()
		port := uint16(first + int(p.next%uint32(n)))
		p.next++
		p.mu.Unlock()
		name := portName + strconv.Itoa(int(port))
		meta := p.meta(g, partPort, name, p.gateway.Namespace, owner)
		meta.Annotations[annotationPorts] = strconv.Itoa(int(port))
		_, err := p.create(ctx, p.path(p.gateway.Namespace, "configmaps"), configMap{
			APIVersion: "v1", Kind: "ConfigMap", Metadata: meta,
		})
		if kube.IsExists(err) {
			continue
		}
		if err != nil {
			return 0, err
		}
		return port, nil
	}
	return 0, ErrNoPorts
}

// service reserves the target ports and creates the Service of the
// generation.
func (in *instance) service(ctx context.Context, namespace Owner) error {
	p := in.p
	wanted := slices.Clone(in.plan.ports)
	if in.plan.dns {
		wanted = append(wanted, dnsPort)
	}
	var ports []servicePort
	var tcp, udp []uint16
	for _, port := range wanted {
		target, err := p.reserve(ctx, in.gen, namespace)
		if err != nil {
			return err
		}
		protocols := []string{"TCP"}
		if port == dnsPort && in.plan.dns {
			protocols = []string{"TCP", "UDP"}
			udp = append(udp, target)
		}
		tcp = append(tcp, target)
		for _, protocol := range protocols {
			ports = append(ports, servicePort{
				Name:     fmt.Sprintf("p%d-%s", port, map[string]string{"TCP": "tcp", "UDP": "udp"}[protocol]),
				Protocol: protocol, Port: port, TargetPort: target,
			})
			in.forwards = append(in.forwards, Forward{Service: port, Target: target, UDP: protocol == "UDP"})
		}
	}
	owner := in.anchors[p.gateway.Namespace]
	var got service
	err := p.api.Create(ctx, p.path(p.gateway.Namespace, "services"), service{
		APIVersion: "v1", Kind: "Service", Metadata: p.meta(in.gen, partService, in.gen.name, p.gateway.Namespace, owner),
		Spec: serviceSpec{Selector: p.gateway.Selector, Ports: ports, IPFamilyPolicy: "PreferDualStack"},
	}, &got)
	if err != nil {
		return err
	}
	// Admission must not have changed where the ports lead.
	for _, want := range ports {
		if !slices.ContainsFunc(got.Spec.Ports, func(have servicePort) bool {
			return have.Port == want.Port && have.Protocol == want.Protocol && samePort(have.TargetPort, want.TargetPort)
		}) {
			return errService
		}
	}
	ips := got.Spec.ClusterIPs
	if len(ips) == 0 {
		ips = []string{got.Spec.ClusterIP}
	}
	for _, s := range ips {
		a, err := netip.ParseAddr(s)
		if err != nil {
			return errNoAddress
		}
		in.addresses = append(in.addresses, a)
	}
	in.rules = Rules{
		Name: in.gen.name, Namespace: p.namespaces.Workload, Labels: p.labels(in.gen, partWorkload),
		Egress: []Peer{{Namespace: p.gateway.Namespace, Labels: p.gateway.Selector, TCP: tcp, UDP: udp}},
		Owner:  in.anchors[p.namespaces.Workload], PeerOwner: owner,
	}
	return nil
}

func samePort(have, want any) bool { return fmt.Sprint(have) == fmt.Sprint(want) }

func (in *instance) attachment(sources []netip.Addr) Attachment {
	return Attachment{
		ID: in.gen.id, Generation: in.gen.generation, Ports: slices.Clone(in.forwards),
		Addresses: slices.Clone(in.addresses), Sources: slices.Clone(sources),
		Namespace: in.p.namespaces.Workload, Labels: maps.Clone(in.rules.Labels),
	}
}

// checkPolicies reads the policies back. What is missing, wider or cannot be
// read is recorded, and refuses unless waived.
func (in *instance) checkPolicies(ctx context.Context) error {
	state, err := in.p.policies(ctx, in.rules)
	in.mu.Lock()
	state.record(in.found)
	in.mu.Unlock()
	if err != nil {
		return in.unshown(err)
	}
	if len(state.wider)+len(state.exposed) == 0 {
		return nil
	}
	return in.refuseIfFailing()
}

// unshown is the error for policies that could not be shown to be as they were
// made: a refusal, unless the server only did not answer.
func (in *instance) unshown(err error) error {
	if transient(err) {
		return err
	}
	return fmt.Errorf("%w: %w", violations{{
		Guarantee: isolation.FailsClosed, Reason: "the policies cannot be shown: " + kube.Clean(err.Error()),
		Remedy: "see the isolation guide of workload/kubernetes",
	}}.refuse(in.cluster.platform()), err)
}

// refuseIfFailing checks only what has been disproved, before everything has
// been looked at.
func (in *instance) refuseIfFailing() error {
	var problems violations
	// Logged once the lock is free: the handler is the caller's.
	var notes []func()
	defer func() {
		for _, note := range notes {
			note()
		}
	}()
	note := func(message string, g isolation.Guarantee, detail string) {
		notes = append(notes, func() { in.warn(message, "guarantee", g, "detail", detail) })
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	for _, g := range isolation.Guarantees() {
		e := in.found[g]
		if e == nil || !e.missing {
			continue
		}
		remedy := "see the isolation guide of workload/kubernetes"
		if _, waived := in.plan.profile.Waive[g]; waived {
			switch {
			case len(e.reached) == 0:
				if !e.warnedConfig && slices.Contains(e.by, isolation.ByConfig) {
					e.warnedConfig = true
					note("kubernetes: the settings disprove a waived guarantee", g, e.told())
				}
				continue
			case slices.Contains(in.p.accepted, g):
				if !e.warnedReached {
					e.warnedReached = true
					note("kubernetes: an accepted attempt reached what a guarantee forbids", g, e.told())
				}
				continue
			}
			remedy = "a waiver does not cover what was reached: close the way, or accept it with WithAcceptReached"
		}
		problems = append(problems, isolation.Problem{Guarantee: g, Reason: "does not hold: " + e.told(), Remedy: remedy})
	}
	if problems == nil {
		return nil
	}
	return problems.refuse(in.cluster.platform())
}

type policyState struct{ wider, exposed []string }

func (s policyState) record(f findings) {
	if len(s.wider) > 0 {
		for _, g := range networkGuarantees() {
			f.add(g, isolation.Missing, isolation.ByConfig, "other policies give more: "+join(s.wider))
		}
	}
	if len(s.exposed) > 0 {
		f.add(isolation.ArrivalIdentity, isolation.Missing, isolation.ByConfig,
			"the gateway admits others to the target ports: "+join(s.exposed))
	}
}

// policies reads back everything that says what the Pod of r may reach and
// who may reach its ports. An error means that it could not be shown.
func (p *Platform) policies(ctx context.Context, r Rules) (policyState, error) {
	var s policyState
	if err := p.network.Verify(ctx, r); err != nil {
		return s, fmt.Errorf("kubernetes: read back the policy: %w", err)
	}
	var err error
	if s.wider, err = p.network.Widening(ctx, r); err != nil {
		return s, fmt.Errorf("kubernetes: look for other policies: %w", err)
	}
	if s.exposed, err = p.network.Exposed(ctx, r); err != nil {
		return s, fmt.Errorf("kubernetes: ingress policy of the gateway: %w", err)
	}
	return s, nil
}

// createPod creates the injected files and the Pod, waits until it has
// addresses, and tells the gateway about them.
func (in *instance) createPod(ctx context.Context) error {
	p := in.p
	namespace := p.namespaces.Workload
	owner := in.anchors[namespace]
	var chunks []string
	if len(in.plan.files) > 0 {
		var manifest gate.Manifest
		add := func(data map[string]string, binary map[string][]byte) error {
			name := in.gen.name + "-f" + strconv.Itoa(len(chunks))
			_, err := p.create(ctx, p.path(namespace, "configmaps"), configMap{
				APIVersion: "v1", Kind: "ConfigMap", Metadata: p.meta(in.gen, partFiles, name, namespace, owner),
				Data: data, BinaryData: binary,
			})
			chunks = append(chunks, name)
			return err
		}
		for i, f := range in.plan.files {
			entry := gate.File{Name: fileName(i), Mode: f.mode, Size: int64(len(f.data)), SHA256: f.sum}
			for rest := f.data; len(rest) > 0; {
				n := min(len(rest), chunkSize)
				key := fileName(i) + "-" + strconv.Itoa(len(entry.Chunks))
				if err := add(nil, map[string][]byte{key: rest[:n]}); err != nil {
					return err
				}
				entry.Chunks = append(entry.Chunks, key)
				rest = rest[n:]
			}
			manifest.Files = append(manifest.Files, entry)
		}
		data, err := json.Marshal(manifest)
		if err != nil {
			return fmt.Errorf("kubernetes: %w", err)
		}
		if err := add(map[string]string{gate.ManifestName: string(data)}, nil); err != nil {
			return err
		}
	}
	nameservers := make([]string, len(in.addresses))
	for i, a := range in.addresses {
		nameservers[i] = a.String()
	}
	meta := p.meta(in.gen, partWorkload, in.gen.name, namespace, owner)
	in.want = p.workloadPod(meta, in.plan, nameservers, chunks)
	created, err := p.create(ctx, p.path(namespace, "pods"), in.want)
	if err != nil {
		return err
	}
	in.mu.Lock()
	in.podUID = created.UID
	in.mu.Unlock()

	wait, cancel := context.WithTimeout(ctx, p.gateTimeout)
	defer cancel()
	got, err := p.await(wait, namespace, in.gen.name, func(got *pod) bool { return len(got.Status.PodIPs) > 0 })
	if err != nil {
		return err
	}
	in.node = got.Spec.NodeName
	if in.rules.AddedLabels, err = p.topology(ctx, in.node, got.Metadata.Labels); err != nil {
		return err
	}
	if in.sources, err = addresses(got.Status.PodIPs); err != nil {
		return err
	}
	hosts := got.Status.HostIPs
	if len(hosts) == 0 {
		hosts = []podIP{{IP: got.Status.HostIP}}
	}
	if in.hosts, err = addresses(hosts); err != nil {
		return err
	}
	if err := p.network.Programmed(ctx, in.rules, in.podUID); err != nil && !errors.Is(err, ErrNoSignal) {
		return fmt.Errorf("kubernetes: the policy is not in force: %w", err)
	}
	return p.caller(ctx, "admit", func(ctx context.Context) error {
		return p.gateway.Controller.Admit(ctx, in.attachment(in.sources))
	})
}

func addresses(list []podIP) ([]netip.Addr, error) {
	out := make([]netip.Addr, 0, len(list))
	for _, ip := range list {
		a, err := netip.ParseAddr(ip.IP)
		if err != nil {
			return nil, errNoAddress
		}
		out = append(out, a)
	}
	return out, nil
}

// topology returns those of the labels of a Pod that the admission plugin
// PodTopologyLabels of Kubernetes adds: the zone and region of its node, with
// the values of the node. Any other label that the platform did not set stays a
// change of the Pod.
func (p *Platform) topology(ctx context.Context, name string, labels map[string]string) (map[string]string, error) {
	var n node
	if err := p.api.Get(ctx, "/api/v1/nodes/"+url.PathEscape(name), &n); err != nil {
		return nil, fmt.Errorf("kubernetes: read the node of the Pod: %w", err)
	}
	added := map[string]string{}
	for _, key := range []string{"topology.kubernetes.io/zone", "topology.kubernetes.io/region"} {
		if v, ok := labels[key]; ok && v == n.Metadata.Labels[key] {
			added[key] = v
		}
	}
	return added, nil
}

var errPodEnded = errors.New("kubernetes: the Pod ended or cannot start")

// await reads a Pod until done says so.
func (p *Platform) await(ctx context.Context, namespace, name string, done func(*pod) bool) (*pod, error) {
	for {
		var got pod
		if err := p.api.Get(ctx, p.path(namespace, "pods/"+name), &got); err != nil {
			return nil, err
		}
		if done(&got) {
			return &got, nil
		}
		if why := got.Status.stuck(); why != "" {
			return nil, fmt.Errorf("%w: %s", errPodEnded, kube.Clean(why))
		}
		if got.Status.Phase == "Failed" || got.Status.Phase == "Succeeded" || got.Metadata.DeletionTimestamp != "" {
			return nil, fmt.Errorf("%w: %s %s", errPodEnded, kube.Clean(got.Status.Phase), kube.Clean(got.Status.Reason))
		}
		select {
		case <-p.clock.After(p.poll):
		case <-ctx.Done():
			return nil, fmt.Errorf("kubernetes: wait for the Pod %s: %w", name, ctx.Err())
		}
	}
}

// verify reads the Pod and the policies back.
func (in *instance) verify(ctx context.Context) error {
	var raw json.RawMessage
	path := in.p.path(in.p.namespaces.Workload, "pods/"+in.gen.name)
	if err := in.p.api.Get(ctx, path, &raw); err != nil {
		return err
	}
	var got pod
	if err := json.Unmarshal(raw, &got); err != nil {
		return fmt.Errorf("kubernetes: %w", err)
	}
	refuse := func(g isolation.Guarantee, reason string) error {
		return violations{{Guarantee: g, Reason: reason, Remedy: "see what else changes Pods of the namespace"}}.refuse(in.cluster.platform())
	}
	switch {
	case got.Metadata.UID != in.podUID:
		return refuse(isolation.FailsClosed, "the Pod was replaced")
	case samePod(raw, in.want, in.rules.AddedLabels) != nil:
		return refuse(isolation.FixedNetwork, samePod(raw, in.want, in.rules.AddedLabels).Error())
	case statusOf(got.Status.InitContainerStatuses, containerGate).State.Running == nil:
		return refuse(isolation.VerifiedFirst, "the start gate does not run")
	}
	if s := statusOf(got.Status.ContainerStatuses, containerWorkload).State; s.Running != nil || s.Terminated != nil {
		return refuse(isolation.VerifiedFirst, "the workload's container exists before the start")
	}
	if err := in.checkPolicies(ctx); err != nil {
		return err
	}
	in.mu.Lock()
	defer in.mu.Unlock()
	in.found.configured()
	return nil
}
