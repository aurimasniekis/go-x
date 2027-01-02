package calico

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"time"

	"github.com/aurimasniekis/go-x/workload/kubernetes"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/evidence"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/kube"
)

const namespaceName = "kubernetes.io/metadata.name"

var namePattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,34}[a-z0-9])?$`)

// Network is the [kubernetes.Network] of Calico. It is immutable and safe for
// concurrent use.
type Network struct {
	api             *kube.Client
	prefix          string
	daemonNamespace string
	daemonName      string
	callTimeout     time.Duration
}

var _ kubernetes.Network = (*Network)(nil)

// Option configures a [Network].
type Option func(*Network) error

// WithNamePrefix begins the names of the policies that are not tied to a
// workload: the default deny and the gateway's allowance for the control
// namespace. Default [kubernetes.DefaultNamePrefix].
func WithNamePrefix(prefix string) Option {
	return func(n *Network) error {
		if !namePattern.MatchString(prefix) {
			return fmt.Errorf("%w: name prefix", kubernetes.ErrInvalidOption)
		}
		n.prefix = prefix
		return nil
	}
}

// WithDaemonSet names the DaemonSet that runs Felix, whose environment
// overrides Calico's configuration resources. Default kube-system,
// calico-node; an installation by the Tigera operator uses calico-system.
func WithDaemonSet(namespace, name string) Option {
	return func(n *Network) error {
		if !namePattern.MatchString(namespace) || !namePattern.MatchString(name) {
			return fmt.Errorf("%w: daemon set", kubernetes.ErrInvalidOption)
		}
		n.daemonNamespace, n.daemonName = namespace, name
		return nil
	}
}

// WithCallTimeout bounds every call of the API server. Default
// [kubernetes.DefaultCallTimeout].
func WithCallTimeout(d time.Duration) Option {
	return func(n *Network) error {
		if d <= 0 {
			return fmt.Errorf("%w: call timeout must be positive", kubernetes.ErrInvalidOption)
		}
		n.callTimeout = d
		return nil
	}
}

// New returns the network of a cluster. It does no I/O and returns
// [kubernetes.ErrInvalidOption] for what it cannot use.
func New(api kubernetes.API, opts ...Option) (*Network, error) {
	n := &Network{
		prefix: kubernetes.DefaultNamePrefix, daemonNamespace: "kube-system", daemonName: "calico-node",
		callTimeout: kubernetes.DefaultCallTimeout,
	}
	for _, o := range opts {
		if o == nil {
			return nil, fmt.Errorf("%w: a nil option", kubernetes.ErrInvalidOption)
		}
		if err := o(n); err != nil {
			return nil, err
		}
	}
	client := api.Client
	if client == nil {
		client = &http.Client{}
	}
	c, err := kube.New(api.URL, client, n.callTimeout)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", kubernetes.ErrInvalidOption, err)
	}
	n.api = c
	return n, nil
}

// Name is "calico".
func (*Network) Name() string { return "calico" }

// Proven marks the network as one that the integration suite of the module
// covers. It returns the network itself.
func (n *Network) Proven(evidence.Token) any { return n }

// Programmed returns [kubernetes.ErrNoSignal]: Calico does not say when Felix
// has put a policy in place, so the probe decides.
func (*Network) Programmed(context.Context, kubernetes.Rules, string) error {
	return kubernetes.ErrNoSignal
}

func policies(namespace string) string {
	return "/apis/networking.k8s.io/v1/namespaces/" + namespace + "/networkpolicies"
}

func (n *Network) denyName() string { return n.prefix + "-default-deny" }

func ingressName(r kubernetes.Rules) string { return r.Name + "-in" }

var errMismatch = errors.New("calico: the policy is not as it was made")

func (n *Network) defaultDeny(namespace string) networkPolicy {
	return networkPolicy{
		APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy",
		Metadata: meta{Name: n.denyName(), Namespace: namespace},
		Spec:     policySpec{PolicyTypes: []string{"Ingress", "Egress"}},
	}
}

// ensure creates a policy, or accepts the one that is there if it says the
// same.
func (n *Network) ensure(ctx context.Context, want networkPolicy) error {
	err := n.api.Create(ctx, policies(want.Metadata.Namespace), want, nil)
	if kube.IsExists(err) {
		return n.same(ctx, want)
	}
	if err != nil {
		return fmt.Errorf("calico: create the policy %s: %w", want.Metadata.Name, err)
	}
	return nil
}

// same reads a policy back and compares what it allows and whom it selects.
func (n *Network) same(ctx context.Context, want networkPolicy) error {
	var got networkPolicy
	if err := n.api.Get(ctx, policies(want.Metadata.Namespace)+"/"+want.Metadata.Name, &got); err != nil {
		return fmt.Errorf("calico: read the policy %s: %w", want.Metadata.Name, err)
	}
	a, b := got.Spec, want.Spec
	slices.Sort(a.PolicyTypes)
	slices.Sort(b.PolicyTypes)
	if got.Metadata.DeletionTimestamp != "" || !maps.Equal(got.Metadata.Labels, want.Metadata.Labels) ||
		!reflect.DeepEqual(normalized(a), normalized(b)) {
		return fmt.Errorf("%w: %s", errMismatch, want.Metadata.Name)
	}
	return nil
}

// normalized makes port numbers comparable, which arrive from JSON as floats.
func normalized(s policySpec) policySpec {
	for _, rules := range [][]rule{s.Ingress, s.Egress} {
		for i := range rules {
			ports := slices.Clone(rules[i].Ports)
			for j := range ports {
				ports[j].Port = fmt.Sprint(ports[j].Port)
			}
			rules[i].Ports = ports
		}
	}
	return s
}

// Baseline creates the default deny of a workload namespace, or checks the one
// that is there. It is never removed.
func (n *Network) Baseline(ctx context.Context, namespace string) error {
	return n.ensure(ctx, n.defaultDeny(namespace))
}

func check(r kubernetes.Rules) error {
	bad := func(what string) error { return fmt.Errorf("%w: %s", kubernetes.ErrInvalidRules, what) }
	switch {
	case r.Name == "" || r.Namespace == "" || r.Labels[kube.LabelInstance] == "":
		return bad("no name, namespace or label of the workload")
	case len(r.Egress) == 0:
		return bad("no peer")
	}
	for _, p := range r.Egress {
		// A rule without ports or labels would allow everything.
		if p.Namespace == "" || len(p.Labels) == 0 || len(p.TCP)+len(p.UDP) == 0 ||
			slices.Contains(p.TCP, 0) || slices.Contains(p.UDP, 0) {
			return bad("a peer without namespace, labels or ports")
		}
	}
	return nil
}

func ports(p kubernetes.Peer) []port {
	var out []port
	for _, n := range p.TCP {
		out = append(out, port{Protocol: "TCP", Port: int(n)})
	}
	for _, n := range p.UDP {
		out = append(out, port{Protocol: "UDP", Port: int(n)})
	}
	return out
}

func selectNamespace(name string) *labelSelector {
	return &labelSelector{MatchLabels: map[string]string{namespaceName: name}}
}

func owners(o kubernetes.Owner) []ownerReference {
	if o.UID == "" {
		return nil
	}
	return []ownerReference{{APIVersion: o.APIVersion, Kind: o.Kind, Name: o.Name, UID: o.UID}}
}

func egress(r kubernetes.Rules) networkPolicy {
	p := networkPolicy{
		APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy",
		Metadata: meta{Name: r.Name, Namespace: r.Namespace, Labels: r.Labels, OwnerReferences: owners(r.Owner)},
		Spec:     policySpec{PodSelector: labelSelector{MatchLabels: r.Labels}, PolicyTypes: []string{"Egress"}},
	}
	for _, to := range r.Egress {
		p.Spec.Egress = append(p.Spec.Egress, rule{
			To: []peer{{
				NamespaceSelector: selectNamespace(to.Namespace),
				PodSelector:       &labelSelector{MatchLabels: to.Labels},
			}},
			Ports: ports(to),
		})
	}
	return p
}

// Apply creates the egress policy of r. Ports of r.Egress that a Service of
// the peer's namespace has as a Service port with another target port are
// refused with [kubernetes.ErrInvalidRules]: policies see the target port
// only.
func (n *Network) Apply(ctx context.Context, r kubernetes.Rules) error {
	if err := check(r); err != nil {
		return err
	}
	for _, p := range r.Egress {
		if err := n.servicePorts(ctx, p); err != nil {
			return err
		}
	}
	return n.ensure(ctx, egress(r))
}

func (n *Network) servicePorts(ctx context.Context, p kubernetes.Peer) error {
	services, err := kube.List[serviceObject](ctx, n.api, "/api/v1/namespaces/"+p.Namespace+"/services", "")
	if err != nil {
		return fmt.Errorf("calico: list services: %w", err)
	}
	service, target := map[string]bool{}, map[string]bool{}
	for i := range services {
		s := &services[i]
		if len(s.Spec.Selector) == 0 || !subset(s.Spec.Selector, p.Labels) {
			continue
		}
		for _, sp := range s.Spec.Ports {
			protocol := sp.Protocol
			if protocol == "" {
				protocol = "TCP"
			}
			to := fmt.Sprint(sp.TargetPort)
			if sp.TargetPort == nil {
				to = strconv.Itoa(sp.Port)
			}
			// A named target port says nothing about the number.
			if _, err := strconv.Atoi(to); err != nil {
				continue
			}
			target[protocol+to] = true
			if to != strconv.Itoa(sp.Port) {
				service[protocol+strconv.Itoa(sp.Port)] = true
			}
		}
	}
	for _, q := range ports(p) {
		key := q.Protocol + fmt.Sprint(q.Port)
		if service[key] && !target[key] {
			return fmt.Errorf("%w: %s port %v is a Service port; policies need the target port",
				kubernetes.ErrInvalidRules, q.Protocol, q.Port)
		}
	}
	return nil
}

func subset(part, whole map[string]string) bool {
	for k, v := range part {
		if w, ok := whole[k]; !ok || w != v {
			return false
		}
	}
	return true
}

// Verify reads the default deny and the egress policy of r back.
func (n *Network) Verify(ctx context.Context, r kubernetes.Rules) error {
	if err := check(r); err != nil {
		return err
	}
	if err := n.same(ctx, n.defaultDeny(r.Namespace)); err != nil {
		return err
	}
	return n.same(ctx, egress(r))
}

// Guard creates the ingress policy of the gateway Pods for r, and once the
// allowance of the control namespace for the closed port.
func (n *Network) Guard(ctx context.Context, r kubernetes.Rules, control kubernetes.Peer) error {
	if err := check(r); err != nil {
		return err
	}
	for _, to := range r.Egress {
		guard := networkPolicy{
			APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy",
			Metadata: meta{Name: ingressName(r), Namespace: to.Namespace, Labels: r.Labels, OwnerReferences: owners(r.PeerOwner)},
			Spec: policySpec{
				PodSelector: labelSelector{MatchLabels: to.Labels}, PolicyTypes: []string{"Ingress"},
				Ingress: []rule{{
					From: []peer{{
						NamespaceSelector: selectNamespace(r.Namespace),
						PodSelector:       &labelSelector{MatchLabels: r.Labels},
					}},
					Ports: ports(to),
				}},
			},
		}
		if len(control.TCP)+len(control.UDP) > 0 {
			sum := sha256.Sum256([]byte(fmt.Sprint(to.Labels, control.Namespace, control.TCP, control.UDP)))
			standing := networkPolicy{
				APIVersion: "networking.k8s.io/v1", Kind: "NetworkPolicy",
				Metadata: meta{Name: n.prefix + "-control-" + hex.EncodeToString(sum[:4]), Namespace: to.Namespace},
				Spec: policySpec{
					PodSelector: labelSelector{MatchLabels: to.Labels}, PolicyTypes: []string{"Ingress"},
					Ingress: []rule{{From: []peer{{NamespaceSelector: selectNamespace(control.Namespace)}}, Ports: ports(control)}},
				},
			}
			if err := n.ensure(ctx, standing); err != nil {
				return err
			}
		}
		if err := n.ensure(ctx, guard); err != nil {
			return err
		}
	}
	return nil
}

// Remove deletes the egress and ingress policy of r, if they carry all of
// r.Labels.
func (n *Network) Remove(ctx context.Context, r kubernetes.Rules) error {
	if r.Name == "" || len(r.Labels) == 0 {
		return fmt.Errorf("%w: no name or labels", kubernetes.ErrInvalidRules)
	}
	var errs []error
	remove := func(namespace, name string) {
		path := policies(namespace) + "/" + name
		var got networkPolicy
		err := n.api.Get(ctx, path, &got)
		switch {
		case kube.IsNotFound(err):
		case err != nil:
			errs = append(errs, err)
		case subset(r.Labels, got.Metadata.Labels):
			if err := n.api.Delete(ctx, path, got.Metadata.UID, -1); err != nil && !kube.IsConflict(err) {
				errs = append(errs, err)
			}
		}
	}
	remove(r.Namespace, r.Name)
	for _, p := range r.Egress {
		remove(p.Namespace, ingressName(r))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("calico: remove: %w", err)
	}
	return nil
}
