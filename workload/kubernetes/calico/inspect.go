package calico

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"math/bits"
	"net/url"
	"slices"
	"strings"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/kubernetes"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/kube"
)

// The API groups of Calico: its custom resources, and the same through its API
// server. One of them is enough.
func groups() []string {
	return []string{"/apis/crd.projectcalico.org/v1", apiServerGroup}
}

const apiServerGroup = "/apis/projectcalico.org/v3"

var errNotServed = errors.New("calico: the API server does not serve the resource")

// calicoList lists a resource of Calico through every group that serves it. A
// resource that no group serves is an error.
func calicoList[T any](ctx context.Context, n *Network, path string) ([]T, error) {
	var all []T
	served := false
	for _, group := range groups() {
		list, err := kube.List[T](ctx, n.api, group+path, "")
		if kube.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("calico: list %s: %w", path, err)
		}
		served = true
		all = append(all, list...)
	}
	if !served {
		return nil, fmt.Errorf("%w: %s", errNotServed, path)
	}
	return all, nil
}

// The resources of Calico, besides its policies, that can widen access. A set
// of addresses is matched by the selectors of policies like a Pod is.
const (
	tiersPath      = "/tiers"
	globalSetsPath = "/globalnetworksets"
	setsPath       = "/networksets" // of every namespace
	endpointsPath  = "/hostendpoints"
)

// passing names the tier "default" if it does not end in a deny: what no policy
// matched then goes on to the profile of the namespace, which allows it, so the
// default deny denies nothing.
func (n *Network) passing(ctx context.Context) ([]string, error) {
	tiers, err := calicoList[tier](ctx, n, tiersPath)
	if err != nil {
		return nil, err
	}
	var out []string
	for i := range tiers {
		t := &tiers[i]
		if action := t.Spec.DefaultAction; t.Metadata.Name == "default" && action != "" && action != "Deny" {
			out = append(out, "the Calico Tier default has the default action "+kube.Clean(action))
		}
	}
	return out, nil
}

// networkSets are the sets of addresses: NetworkSets, GlobalNetworkSets and
// HostEndpoints, whose addresses the selectors of policies match in the same
// way.
func (n *Network) networkSets(ctx context.Context) ([]networkSet, error) {
	var all []networkSet
	for _, of := range []struct{ path, kind string }{
		{globalSetsPath, "GlobalNetworkSet"}, {setsPath, "NetworkSet"}, {endpointsPath, "HostEndpoint"},
	} {
		list, err := calicoList[networkSet](ctx, n, of.path)
		if err != nil {
			return nil, err
		}
		for i := range list {
			list[i].kind = of.kind
		}
		all = append(all, list...)
	}
	return all, nil
}

// taken names the sets of addresses that a peer, the Pods of a namespace with the
// labels, may stand for: Calico turns a peer into a selector over labels, which
// sets match too. What cannot be decided counts as matching.
func taken(sets []networkSet, namespace string, labels map[string]string) []string {
	var out []string
	for i := range sets {
		m := &sets[i].Metadata
		// A set has the labels of its namespace unless its own say otherwise,
		// and one without a namespace only its own.
		if m.Namespace != namespace && m.Labels["pcns."+namespaceName] != namespace {
			continue
		}
		matching := true
		for k, v := range labels {
			// What Calico makes of its own labels is not known here.
			if have, ok := m.Labels[k]; (!ok || have != v) && !strings.Contains(k, "projectcalico.org") {
				matching = false
			}
		}
		if matching {
			name := "Calico " + sets[i].kind + " " + m.Name
			if m.Namespace != "" {
				name = "Calico " + sets[i].kind + " " + m.Namespace + "/" + m.Name
			}
			out = append(out, name+" matches a peer of the policy")
		}
	}
	return out
}

// The API of cluster-wide policies, which may or may not be installed, and
// what is known of it.
const adminGroup = "/apis/policy.networking.k8s.io"

func adminVersions() map[string][]string {
	return map[string][]string{
		"v1alpha1": {"adminnetworkpolicies", "baselineadminnetworkpolicies"},
		"v1alpha2": {"clusternetworkpolicies"},
	}
}

func adminPaths() []string {
	var paths []string
	for _, version := range slices.Sorted(maps.Keys(adminVersions())) {
		for _, resource := range adminVersions()[version] {
			paths = append(paths, adminGroup+"/"+version+"/"+resource)
		}
	}
	return paths
}

// adminAllows names the cluster-wide policies that allow or pass anything in
// the direction. Whom they select is not looked at. A version or a resource of
// their API that is not known is named too: nothing is known of what it allows.
func (n *Network) adminAllows(ctx context.Context, ingress bool) ([]string, error) {
	var group struct {
		Versions []struct {
			Version string `json:"version"`
		} `json:"versions"`
	}
	err := n.api.Get(ctx, adminGroup, &group)
	if kube.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("calico: look for cluster policies: %w", err)
	}
	var out []string
	for _, v := range group.Versions {
		known, ok := adminVersions()[v.Version]
		if !ok {
			out = append(out, "cluster policies of the unknown version "+kube.Clean(v.Version))
			continue
		}
		var served struct {
			Resources []struct {
				Name string `json:"name"`
			} `json:"resources"`
		}
		if err := n.api.Get(ctx, adminGroup+"/"+v.Version, &served); err != nil {
			return nil, fmt.Errorf("calico: look for cluster policies: %w", err)
		}
		for _, r := range served.Resources {
			name, _, sub := strings.Cut(r.Name, "/")
			switch {
			case sub:
			case !slices.Contains(known, name):
				out = append(out, "cluster policies of the unknown resource "+kube.Clean(name))
			default:
				allowing, err := n.adminList(ctx, adminGroup+"/"+v.Version+"/"+name, ingress)
				if err != nil {
					return nil, err
				}
				out = append(out, allowing...)
			}
		}
	}
	return out, nil
}

func (n *Network) adminList(ctx context.Context, path string, ingress bool) ([]string, error) {
	list, err := kube.List[adminPolicy](ctx, n.api, path, "")
	if err != nil {
		return nil, fmt.Errorf("calico: list %s: %w", path, err)
	}
	var out []string
	for i := range list {
		rules := list[i].Spec.Egress
		if ingress {
			rules = list[i].Spec.Ingress
		}
		// Only "Deny" is known to allow nothing.
		for _, r := range rules {
			if r.Action != "Deny" {
				out = append(out, "cluster policy "+list[i].Metadata.Name)
				break
			}
		}
	}
	return out, nil
}

// matches reports whether a selector of Kubernetes selects the labels. An
// operator that is not known selects.
func matches(s labelSelector, labels map[string]string) bool {
	if !subset(s.MatchLabels, labels) {
		return false
	}
	for _, e := range s.MatchExpressions {
		value, present := labels[e.Key]
		in := present && slices.Contains(e.Values, value)
		switch {
		case e.Operator == "In" && !in, e.Operator == "NotIn" && in,
			e.Operator == "Exists" && !present, e.Operator == "DoesNotExist" && present:
			return false
		}
	}
	return true
}

// subjects is what Calico's selectors see of a Pod and of its namespace.
type subjects struct{ pod, namespace map[string]string }

func (n *Network) subjects(ctx context.Context, namespace, serviceAccount string, labels map[string]string) (subjects, error) {
	var ns struct {
		Metadata meta `json:"metadata"`
	}
	if err := n.api.Get(ctx, "/api/v1/namespaces/"+namespace, &ns); err != nil {
		return subjects{}, fmt.Errorf("calico: read the namespace: %w", err)
	}
	if serviceAccount == "" {
		serviceAccount = "default"
	}
	s := subjects{pod: maps.Clone(labels), namespace: maps.Clone(ns.Metadata.Labels)}
	if s.pod == nil {
		s.pod = map[string]string{}
	}
	if s.namespace == nil {
		s.namespace = map[string]string{}
	}
	s.namespace[namespaceName] = namespace
	s.namespace["projectcalico.org/name"] = namespace
	// Calico gives a Pod the labels of its namespace, and its name.
	for k, v := range s.namespace {
		s.pod["pcns."+k] = v
	}
	s.pod["projectcalico.org/namespace"] = namespace
	s.pod["projectcalico.org/orchestrator"] = "k8s"
	s.pod["projectcalico.org/serviceaccount"] = serviceAccount
	return s, nil
}

func (s subjects) selectedBy(p *calicoPolicy, global bool) bool {
	if !mayMatch(p.Spec.Selector, s.pod) {
		return false
	}
	return !global || strings.TrimSpace(p.Spec.NamespaceSelector) == "" ||
		mayMatch(p.Spec.NamespaceSelector, s.namespace)
}

// allows reports whether one of the rules lets traffic through: Pass hands it
// on to profiles, which allow it.
func allows(rules []calicoRule, relevant func(calicoRule) bool) bool {
	return slices.ContainsFunc(rules, func(r calicoRule) bool {
		return r.Action != "Deny" && r.Action != "Log" && relevant(r)
	})
}

// copyPrefix begins the names under which the API server of Calico shows the
// policies of Kubernetes of the default tier.
const copyPrefix = "knp.default."

// calicoPolicies are the global policies and those of a namespace. kubernetes
// are the NetworkPolicies of the namespace: what Calico's API server shows as a
// copy of one of them is judged as that. A copy is known by its name and by the
// UID that Calico derives from the original's; anything else that is named like
// a copy is judged as a policy of Calico.
func (n *Network) calicoPolicies(ctx context.Context, namespace string, kubernetes []networkPolicy) (global, namespaced []calicoPolicy, err error) {
	if global, err = calicoList[calicoPolicy](ctx, n, "/globalnetworkpolicies"); err != nil {
		return nil, nil, err
	}
	served := false
	for _, group := range groups() {
		list, err := kube.List[calicoPolicy](ctx, n.api, group+"/namespaces/"+namespace+"/networkpolicies", "")
		if kube.IsNotFound(err) {
			continue
		}
		if err != nil {
			return nil, nil, fmt.Errorf("calico: list the policies of %s: %w", namespace, err)
		}
		served = true
		if group == apiServerGroup {
			list = slices.DeleteFunc(list, func(p calicoPolicy) bool { return isCopy(p.Metadata, kubernetes) })
		}
		namespaced = append(namespaced, list...)
	}
	if !served {
		return nil, nil, fmt.Errorf("%w: networkpolicies", errNotServed)
	}
	return global, namespaced, nil
}

// isCopy reports whether m is Calico's copy of one of the policies.
func isCopy(m meta, originals []networkPolicy) bool {
	name, named := strings.CutPrefix(m.Name, copyPrefix)
	return named && slices.ContainsFunc(originals, func(p networkPolicy) bool {
		uid, ok := copyUID(p.Metadata.UID)
		return ok && p.Metadata.Name == name && m.UID == uid
	})
}

// copyUID is the UID that Calico gives the copy of an object: the bits of each
// byte in reverse order, except in the two bytes that hold the version and the
// variant of the UUID.
func copyUID(uid string) (string, bool) {
	b, err := hex.DecodeString(strings.ReplaceAll(uid, "-", ""))
	if err != nil || len(b) != 16 {
		return "", false
	}
	for i := range b {
		if i != 6 && i != 8 {
			b[i] = bits.Reverse8(b[i])
		}
	}
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[:4], b[4:6], b[6:8], b[8:10], b[10:]), true
}

// Widening names the other policies that select the Pod of r, or may, and
// allow anything.
func (n *Network) Widening(ctx context.Context, r kubernetes.Rules) ([]string, error) {
	if err := check(r); err != nil {
		return nil, err
	}
	// Every label the Pod has, also those that Kubernetes added.
	labels := maps.Clone(r.Labels)
	maps.Copy(labels, r.AddedLabels)
	var out []string
	list, err := kube.List[networkPolicy](ctx, n.api, policies(r.Namespace), "")
	if err != nil {
		return nil, fmt.Errorf("calico: list policies: %w", err)
	}
	for i := range list {
		p := &list[i]
		name := p.Metadata.Name
		if name != r.Name && name != n.denyName() && len(p.Spec.Ingress)+len(p.Spec.Egress) > 0 &&
			matches(p.Spec.PodSelector, labels) {
			out = append(out, "NetworkPolicy "+name)
		}
	}
	s, err := n.subjects(ctx, r.Namespace, "", labels)
	if err != nil {
		return nil, err
	}
	global, namespaced, err := n.calicoPolicies(ctx, r.Namespace, list)
	if err != nil {
		return nil, err
	}
	everything := func(calicoRule) bool { return true }
	add := func(kind string, list []calicoPolicy, isGlobal bool) {
		for i := range list {
			p := &list[i]
			if (allows(p.Spec.Egress, everything) || allows(p.Spec.Ingress, everything)) && s.selectedBy(p, isGlobal) {
				out = append(out, kind+" "+p.Metadata.Name)
			}
		}
	}
	add("Calico GlobalNetworkPolicy", global, true)
	add("Calico NetworkPolicy", namespaced, false)
	for _, ingress := range []bool{false, true} {
		admin, err := n.adminAllows(ctx, ingress)
		if err != nil {
			return nil, err
		}
		out = append(out, admin...)
	}
	passing, err := n.passing(ctx)
	if err != nil {
		return nil, err
	}
	sets, err := n.networkSets(ctx)
	if err != nil {
		return nil, err
	}
	out = append(out, passing...)
	for _, to := range r.Egress {
		out = append(out, taken(sets, to.Namespace, to.Labels)...)
	}
	slices.Sort(out)
	return slices.Compact(out), nil
}

// covers reports whether the ports of a rule may include one of the peer's.
func covers(rules []port, p kubernetes.Peer) bool {
	if len(rules) == 0 {
		return true
	}
	for _, r := range rules {
		protocol := r.Protocol
		if protocol == "" {
			protocol = "TCP"
		}
		var ours []uint16
		switch protocol {
		case "TCP":
			ours = p.TCP
		case "UDP":
			ours = p.UDP
		default:
			continue
		}
		number, numeric := r.Port.(float64)
		for _, o := range ours {
			switch {
			case !numeric: // every port, or a name
				return true
			case float64(o) == number, r.EndPort > 0 && float64(o) >= number && int(o) <= r.EndPort:
				return true
			}
		}
	}
	return false
}

// coversCalico is covers for the destination ports of a rule of Calico, which
// are numbers, ranges such as "80:90" or names.
func coversCalico(list []any, p kubernetes.Peer) bool {
	if len(list) == 0 {
		return true
	}
	ours := slices.Concat(p.TCP, p.UDP)
	for _, v := range list {
		for _, o := range ours {
			switch v := v.(type) {
			case float64:
				if v == float64(o) {
					return true
				}
			case string:
				var low, high int
				if _, err := fmt.Sscanf(v, "%d:%d", &low, &high); err != nil {
					return true
				}
				if int(o) >= low && int(o) <= high {
					return true
				}
			default:
				return true
			}
		}
	}
	return false
}

// onlyWorkload reports whether a source of an ingress rule is at most the
// Pod of r.
func onlyWorkload(from peer, r kubernetes.Rules) bool {
	ns, pod := from.NamespaceSelector, from.PodSelector
	return from.IPBlock == nil && ns != nil && pod != nil &&
		len(ns.MatchExpressions) == 0 && maps.Equal(ns.MatchLabels, map[string]string{namespaceName: r.Namespace}) &&
		pod.MatchLabels[kube.LabelInstance] == r.Labels[kube.LabelInstance] && subset(pod.MatchLabels, r.Labels)
}

// Exposed names what lets anything but the Pod of r reach the ports of
// r.Egress on the peer's Pods.
func (n *Network) Exposed(ctx context.Context, r kubernetes.Rules) ([]string, error) {
	if err := check(r); err != nil {
		return nil, err
	}
	var out []string
	for _, to := range r.Egress {
		found, err := n.exposed(ctx, r, to)
		if err != nil {
			return nil, err
		}
		out = append(out, found...)
	}
	sets, err := n.networkSets(ctx)
	if err != nil {
		return nil, err
	}
	// A policy that admits the Pod of r by its instance label admits a set
	// that carries it.
	out = append(out, taken(sets, r.Namespace, map[string]string{kube.LabelInstance: r.Labels[kube.LabelInstance]})...)
	slices.Sort(out)
	return slices.Compact(out), nil
}

func (n *Network) exposed(ctx context.Context, r kubernetes.Rules, to kubernetes.Peer) ([]string, error) {
	var selector []string
	for _, k := range slices.Sorted(maps.Keys(to.Labels)) {
		selector = append(selector, k+"="+to.Labels[k])
	}
	pods, err := kube.List[podObject](ctx, n.api, "/api/v1/namespaces/"+to.Namespace+"/pods", strings.Join(selector, ","))
	if err != nil {
		return nil, fmt.Errorf("calico: list the gateway Pods: %w", err)
	}
	if len(pods) == 0 {
		return []string{"there is no gateway Pod to judge"}, nil
	}
	list, err := kube.List[networkPolicy](ctx, n.api, policies(to.Namespace), "")
	if err != nil {
		return nil, fmt.Errorf("calico: list policies: %w", err)
	}
	global, namespaced, err := n.calicoPolicies(ctx, to.Namespace, list)
	if err != nil {
		return nil, err
	}
	var out []string
	for i := range pods {
		pod := &pods[i]
		if pod.Spec.HostNetwork {
			out = append(out, "gateway Pod "+pod.Metadata.Name+" uses the host network, where policies do not apply")
		}
		guarded := false
		for j := range list {
			p := &list[j]
			types := p.Spec.PolicyTypes
			if len(types) > 0 && !slices.Contains(types, "Ingress") || !matches(p.Spec.PodSelector, pod.Metadata.Labels) {
				continue
			}
			guarded = true
			for _, rule := range p.Spec.Ingress {
				if !covers(rule.Ports, to) {
					continue
				}
				if len(rule.From) == 0 || slices.ContainsFunc(rule.From, func(f peer) bool { return !onlyWorkload(f, r) }) {
					out = append(out, "NetworkPolicy "+p.Metadata.Name+" admits other sources")
				}
			}
		}
		if !guarded {
			out = append(out, "no ingress policy selects gateway Pod "+pod.Metadata.Name)
		}
		s, err := n.subjects(ctx, to.Namespace, pod.Spec.ServiceAccountName, pod.Metadata.Labels)
		if err != nil {
			return nil, err
		}
		relevant := func(c calicoRule) bool { return coversCalico(c.Destination.Ports, to) }
		add := func(kind string, list []calicoPolicy, isGlobal bool) {
			for j := range list {
				if p := &list[j]; allows(p.Spec.Ingress, relevant) && s.selectedBy(p, isGlobal) {
					out = append(out, kind+" "+p.Metadata.Name+" admits other sources")
				}
			}
		}
		add("Calico GlobalNetworkPolicy", global, true)
		add("Calico NetworkPolicy", namespaced, false)
	}
	admin, err := n.adminAllows(ctx, true)
	if err != nil {
		return nil, err
	}
	return append(out, admin...), nil
}

// felix is a setting of Felix that the guarantees rest on.
type felix struct {
	env, field string
	good       string // the value that holds, which is also Felix's default
}

// settings are what Capabilities reads of Felix.
type settings struct {
	env        map[string]string // by upper case name, from the DaemonSet
	own        map[string]bool   // set by the container itself
	hidden     map[string]bool   // set by a value that cannot be read
	unreadable bool              // any setting may be set by what cannot be read
	configs    []felixConfig
}

type felixConfig struct {
	Metadata meta           `json:"metadata"`
	Spec     map[string]any `json:"spec"`
}

// effective returns every value that Felix may run with on some node: the
// environment overrides the resources.
func (s settings) effective(env, field, fallback string) []string {
	if v, ok := s.env[env]; ok {
		return []string{v}
	}
	var values []string
	byDefault := false
	for _, c := range s.configs {
		if v, ok := c.Spec[field]; ok && v != nil {
			values = append(values, fmt.Sprint(v))
			byDefault = byDefault || c.Metadata.Name == "default"
		}
	}
	if !byDefault {
		values = append(values, fallback)
	}
	return values
}

func (s settings) holds(f felix) bool {
	// A variable of the container overrides what envFrom brings, so it is
	// known whatever else is not.
	if s.hidden[f.env] || s.unreadable && !s.own[f.env] {
		return false
	}
	return !slices.ContainsFunc(s.effective(f.env, f.field, f.good),
		func(v string) bool { return !strings.EqualFold(v, f.good) })
}

func (s settings) any(env, field, want string) bool {
	return slices.ContainsFunc(s.effective(env, field, ""), func(v string) bool { return strings.EqualFold(v, want) })
}

type container struct {
	Name string `json:"name"`
	Env  []struct {
		Name      string `json:"name"`
		Value     string `json:"value"`
		ValueFrom any    `json:"valueFrom"`
	} `json:"env"`
	EnvFrom []struct {
		Prefix       string `json:"prefix"`
		ConfigMapRef *struct {
			Name     string `json:"name"`
			Optional bool   `json:"optional"`
		} `json:"configMapRef"`
	} `json:"envFrom"`
}

// environment fills in the FELIX_ variables of a container: what envFrom
// brings from ConfigMaps, in order, then the variables of the container, which
// override it. A source that cannot be read hides every setting that the
// container does not set itself.
func (n *Network) environment(ctx context.Context, c container, s *settings) error {
	brought := map[string]string{}
	for _, from := range c.EnvFrom {
		ref := from.ConfigMapRef
		if ref == nil {
			// A Secret, which is not read.
			s.unreadable = true
			continue
		}
		var m struct {
			Data map[string]string `json:"data"`
		}
		err := n.api.Get(ctx, "/api/v1/namespaces/"+n.daemonNamespace+"/configmaps/"+url.PathEscape(ref.Name), &m)
		switch {
		case kube.IsNotFound(err) && ref.Optional:
		case unreadable(err):
			s.unreadable = true
		case err != nil:
			return fmt.Errorf("calico: read the ConfigMap %s of Felix: %w", ref.Name, err)
		}
		for name, value := range m.Data {
			if name = strings.ToUpper(from.Prefix + name); strings.HasPrefix(name, "FELIX_") {
				brought[name] = value
			}
		}
	}
	maps.Copy(s.env, brought)
	for _, e := range c.Env {
		name := strings.ToUpper(e.Name)
		if !strings.HasPrefix(name, "FELIX_") {
			continue
		}
		if e.ValueFrom != nil {
			s.hidden[name] = true
			delete(s.env, name)
			continue
		}
		s.env[name], s.own[name] = e.Value, true
	}
	return nil
}

type daemonSet struct {
	Spec struct {
		Template struct {
			Spec struct {
				Containers []container `json:"containers"`
			} `json:"spec"`
		} `json:"template"`
	} `json:"spec"`
}

// unreadable reports an error that is a final answer: the setting cannot be
// read with this account or does not exist.
func unreadable(err error) bool { return kube.IsForbidden(err) || kube.IsNotFound(err) }

func (n *Network) daemonSetPath() string {
	return "/apis/apps/v1/namespaces/" + n.daemonNamespace + "/daemonsets/" + n.daemonName
}

// Capabilities reads the version of Calico and the effective settings of
// Felix: the environment of its DaemonSet, which overrides, and the
// FelixConfiguration resources. A setting that cannot be read counts as not
// holding.
func (n *Network) Capabilities(ctx context.Context) (isolation.Capabilities, error) {
	c := isolation.Capabilities{
		Platform: "calico", Support: isolation.Unverified,
		Features: map[string]bool{
			kubernetes.FeatureHostDrop: false, kubernetes.FeatureNoSpoofing: false, kubernetes.FeatureIPv6: false,
		},
	}
	// Without these the platform could not see what widens access, and would
	// refuse later.
	for _, path := range []string{tiersPath, globalSetsPath, setsPath, endpointsPath} {
		_, err := calicoList[networkSet](ctx, n, path)
		switch {
		case err == nil:
		case unreadable(err) || errors.Is(err, errNotServed):
			c.Support = isolation.Incompatible
			c.Notes = append(c.Notes, "the Calico resource "+strings.TrimPrefix(path, "/")+" cannot be listed")
		default:
			return isolation.Capabilities{}, err
		}
	}
	var ds daemonSet
	if err := n.api.Get(ctx, n.daemonSetPath(), &ds); err != nil {
		if !unreadable(err) {
			return isolation.Capabilities{}, fmt.Errorf("calico: read the DaemonSet of Felix: %w", err)
		}
		c.Support = isolation.Incompatible
		c.Notes = append(c.Notes, "the DaemonSet "+n.daemonNamespace+"/"+n.daemonName+" cannot be read")
		return c, nil
	}
	s := settings{env: map[string]string{}, own: map[string]bool{}, hidden: map[string]bool{}, unreadable: true}
	for _, felixContainer := range ds.Spec.Template.Spec.Containers {
		if felixContainer.Name != "calico-node" {
			continue
		}
		s.unreadable = false
		if err := n.environment(ctx, felixContainer, &s); err != nil {
			return isolation.Capabilities{}, err
		}
	}
	var err error
	s.configs, err = calicoList[felixConfig](ctx, n, "/felixconfigurations")
	if err != nil {
		if _, answered := errors.AsType[*kubernetes.APIError](err); answered && !unreadable(err) {
			return isolation.Capabilities{}, err
		}
		s.unreadable = true
		c.Notes = append(c.Notes, "the FelixConfiguration resources cannot be read")
	}
	if s.unreadable {
		c.Notes = append(c.Notes, "the effective settings of Felix cannot be read")
	}
	c.Features[kubernetes.FeatureHostDrop] = s.holds(felix{"FELIX_DEFAULTENDPOINTTOHOSTACTION", "defaultEndpointToHostAction", "Drop"})
	c.Features[kubernetes.FeatureNoSpoofing] = s.holds(felix{"FELIX_WORKLOADSOURCESPOOFING", "workloadSourceSpoofing", "Disabled"})
	c.Features[kubernetes.FeatureIPv6] = s.holds(felix{"FELIX_IPV6SUPPORT", "ipv6Support", "true"})

	dataplane := "iptables"
	switch {
	case s.any("FELIX_BPFENABLED", "bpfEnabled", "true"):
		dataplane = "ebpf"
	case s.any("FELIX_NFTABLESMODE", "nftablesMode", "Enabled"):
		dataplane = "nftables"
	}
	c.Version = "unknown"
	for _, group := range groups() {
		var info struct {
			Spec struct {
				CalicoVersion string `json:"calicoVersion"`
			} `json:"spec"`
		}
		err := n.api.Get(ctx, group+"/clusterinformations/default", &info)
		if err == nil && info.Spec.CalicoVersion != "" {
			c.Version = kube.Clean(info.Spec.CalicoVersion)
			break
		}
		if err != nil && !unreadable(err) {
			return isolation.Capabilities{}, fmt.Errorf("calico: read the version: %w", err)
		}
	}
	c.Platform = "calico " + c.Version + " (" + dataplane + ")"
	return c, nil
}
