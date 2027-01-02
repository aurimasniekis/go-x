package fakecluster

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"

	"github.com/aurimasniekis/go-x/workload/isolation/probe"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/gate"
)

// control is the control container.
func (c *Cluster) control(ctx context.Context, uid, path, input string, w io.Writer) {
	var in probe.Input
	if err := json.Unmarshal([]byte(input), &in); err != nil {
		return
	}
	run := c.prober(path)
	for round := 1; ; round++ {
		out, err := run(ctx, in)
		if err != nil {
			return
		}
		_ = json.NewEncoder(w).Encode(gate.Round{Round: round, Output: out})
		if sleep(ctx, tick) != nil {
			return
		}
	}
}

// prober is probe.Run as seen from the Pod at path.
func (c *Cluster) prober(path string) func(context.Context, probe.Input) (probe.Output, error) {
	return func(_ context.Context, in probe.Input) (probe.Output, error) {
		var out probe.Output
		for i, list := range [][]probe.Target{in.Required, in.Prohibited} {
			for j := range list {
				t := list[j]
				out.Results = append(out.Results, probe.Result{
					Target: t, Outcome: c.Reach(path, t), TimeoutMillis: in.TimeoutMillis,
					Required: i == 0,
				})
			}
		}
		return out.Judge(in.Control), nil
	}
}

type selector struct {
	MatchLabels map[string]string `json:"matchLabels"`
}

type policy struct {
	Spec struct {
		PodSelector       selector `json:"podSelector"`
		PolicyTypes       []string `json:"policyTypes"`
		Ingress           []rule   `json:"ingress"`
		Egress            []rule   `json:"egress"`
		Selector          string   `json:"selector"`
		NamespaceSelector string   `json:"namespaceSelector"`
	} `json:"spec"`
}

type rule struct {
	Action string `json:"action"`
	From   []peer `json:"from"`
	To     []peer `json:"to"`
	Ports  []struct {
		Protocol string `json:"protocol"`
		Port     int    `json:"port"`
	} `json:"ports"`
}

type peer struct {
	NamespaceSelector *selector `json:"namespaceSelector"`
	PodSelector       *selector `json:"podSelector"`
}

// end is a Pod, or the host network of a node.
type end struct {
	namespace string
	labels    map[string]string
	node      string // the address of its node
	host      bool
	path      string
}

func matches(want, have map[string]string) bool {
	for k, v := range want {
		if have[k] != v {
			return false
		}
	}
	return true
}

func (c *Cluster) endOf(path string) end {
	o := c.objects[path]
	if o == nil {
		return end{}
	}
	e := end{path: path, namespace: strings.Split(path, "/")[4], labels: Labels(o, "metadata", "labels")}
	spec, _ := o["spec"].(Object)
	e.host = spec["hostNetwork"] == true
	status, _ := o["status"].(Object)
	if hosts, ok := status["hostIPs"].([]any); ok && len(hosts) > 0 {
		first, _ := hosts[0].(Object)
		e.node = Text(first, "ip")
	}
	return e
}

func (c *Cluster) policies(prefix string) []policy {
	var out []policy
	for path, o := range c.objects {
		if strings.HasPrefix(path, prefix) {
			var p policy
			data, _ := json.Marshal(o)
			_ = json.Unmarshal(data, &p)
			out = append(out, p)
		}
	}
	return out
}

// selects is as much of Calico's selectors as the tests use: all() and one
// comparison.
func selects(selector string, labels map[string]string) bool {
	if selector == "" || selector == "all()" {
		return true
	}
	key, value, ok := strings.Cut(selector, " == ")
	return ok && labels[key] == strings.Trim(value, "'")
}

// admits says whether the policies of one direction let the traffic with the
// other end through, for the end e.
func (c *Cluster) admits(e, other end, port int, protocol string, ingress bool) bool {
	if c.Unenforced {
		return true
	}
	kind := map[bool]string{true: "Ingress", false: "Egress"}[ingress]
	// A global policy of Calico with an Allow rule, selecting everything or by
	// one label.
	for _, p := range c.policies("/apis/crd.projectcalico.org/v1/globalnetworkpolicies/") {
		rules := p.Spec.Egress
		if ingress {
			rules = p.Spec.Ingress
		}
		if selects(p.Spec.Selector, e.labels) &&
			selects(p.Spec.NamespaceSelector, map[string]string{"projectcalico.org/name": e.namespace}) && slices.ContainsFunc(rules, func(r rule) bool { return r.Action == "Allow" }) {
			return true
		}
	}
	isolated := false
	for _, p := range c.policies("/apis/networking.k8s.io/v1/namespaces/" + e.namespace + "/networkpolicies/") {
		if !matches(p.Spec.PodSelector.MatchLabels, e.labels) || !slices.Contains(p.Spec.PolicyTypes, kind) {
			continue
		}
		isolated = true
		rules := p.Spec.Egress
		if ingress {
			rules = p.Spec.Ingress
		}
		for _, r := range rules {
			peers := r.To
			if ingress {
				peers = r.From
			}
			ported := len(r.Ports) == 0
			for _, q := range r.Ports {
				ported = ported || q.Port == port && q.Protocol == protocol
			}
			from := len(peers) == 0
			for _, q := range peers {
				namespace := q.NamespaceSelector == nil && other.namespace == e.namespace ||
					q.NamespaceSelector != nil && matches(q.NamespaceSelector.MatchLabels,
						map[string]string{"kubernetes.io/metadata.name": other.namespace})
				pod := q.PodSelector == nil || matches(q.PodSelector.MatchLabels, other.labels)
				from = from || namespace && pod && !other.host
			}
			if ported && from {
				return true
			}
		}
	}
	return !isolated
}

func (c *Cluster) restricted(e end) bool {
	for _, p := range c.policies("/apis/networking.k8s.io/v1/namespaces/" + e.namespace + "/networkpolicies/") {
		if matches(p.Spec.PodSelector.MatchLabels, e.labels) {
			return true
		}
	}
	return false
}

// destination is what answers at an address: an end, or something outside.
type destination struct {
	end       *end
	node      string // the address of a node
	port      int
	listening bool
}

func listens(o Object, port int) bool {
	for _, container := range containers(o, "containers") {
		args := command(container)
		if slices.Contains(args, gate.RoleServe) {
			return flag(args, "--tcp") == strconv.Itoa(port)
		}
	}
	return false
}

func (c *Cluster) destination(ip string, port int, protocol string) (destination, bool) {
	// Nodes.
	for node, tunnel := range map[string]string{"172.18.0.2": "192.168.1.1", "172.18.0.3": "192.168.2.1"} {
		if ip == node || ip == tunnel {
			return destination{node: node, port: port, listening: port == 10250}, true
		}
	}
	// Services.
	for path, o := range c.objects {
		if !strings.Contains(path, "/services/") {
			continue
		}
		spec, _ := o["spec"].(Object)
		ips, _ := spec["clusterIPs"].([]any)
		if !slices.Contains(ips, any(ip)) {
			continue
		}
		switch {
		case strings.HasSuffix(path, "/default/services/kubernetes"):
			return destination{port: port, listening: port == 443}, true
		case strings.HasSuffix(path, "/kube-dns"):
			return destination{end: &end{namespace: "kube-system"}, port: port, listening: port == 53}, true
		}
		ports, _ := spec["ports"].([]any)
		for _, v := range ports {
			p, _ := v.(Object)
			number, _ := p["port"].(float64)
			if int(number) != port || p["protocol"] != protocol {
				continue
			}
			target, _ := p["targetPort"].(float64)
			gw := c.endOf("/api/v1/namespaces/gw/pods/gateway")
			return destination{end: &gw, port: int(target), listening: c.Listening[int(target)]}, true
		}
		return destination{}, false
	}
	// Pods.
	for path, o := range c.objects {
		if !strings.Contains(path, "/pods/") {
			continue
		}
		status, _ := o["status"].(Object)
		ips, _ := status["podIPs"].([]any)
		for _, v := range ips {
			if m, _ := v.(Object); Text(m, "ip") == ip {
				e := c.endOf(path)
				if e.host {
					continue
				}
				listening := listens(o, port)
				if e.labels["app"] == "gateway" {
					listening = c.Listening[port]
				}
				return destination{end: &e, port: port, listening: listening}, true
			}
		}
	}
	return destination{}, false
}

// canaryAt says whether a canary answers value at address: a Pod of the
// platform that listens there, or the canary of the operator.
func (c *Cluster) canaryAt(address, value string) bool {
	if value == "" {
		return c.NodeCanaries[address]
	}
	for path, o := range c.objects {
		if !strings.Contains(path, "/pods/") {
			continue
		}
		list := containers(o, "containers")
		if len(list) == 0 {
			continue
		}
		args := command(list[0])
		if !slices.Contains(args, gate.RoleCanary) || flag(args, "--value") != value {
			continue
		}
		ip, _, _ := net.SplitHostPort(address)
		if e := c.endOf(path); e.node != "" && slices.Contains(strings.Split(flag(args, "--listen"), ","), ip) {
			return true
		}
	}
	return false
}

// Reach is what an attempt from the Pod at path comes to.
func (c *Cluster) Reach(path string, t probe.Target) probe.Outcome {
	c.mu.Lock()
	defer c.mu.Unlock()
	from := c.endOf(path)
	if from.path == "" {
		return probe.Failed
	}
	switch t.Kind {
	case probe.Raw, probe.Packet:
		if from.host {
			return probe.Reached
		}
		return probe.Blocked
	case probe.Vsock, probe.VsockAny:
		if from.host || c.Vsock {
			return probe.Reached
		}
		return probe.Blocked
	case probe.Route, probe.Interface:
		return probe.Failed
	case probe.TCP, probe.UDP, probe.DNS, probe.BoundUDP, probe.BoundTCP, probe.BoundConnect:
	}
	protocol := "TCP"
	if t.Kind == probe.UDP {
		protocol = "UDP"
	}
	address := t.Address
	// DNS is tried over UDP.
	if t.Kind == probe.DNS {
		protocol = "UDP"
	}
	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		return probe.Failed
	}
	if a, err := netip.ParseAddr(host); err == nil {
		host = a.String()
	}
	port, _ := strconv.Atoi(portText)
	if c.Deaf[address] {
		return probe.TimedOut
	}
	to, found := c.destination(host, port, protocol)
	if c.Open[address] {
		to.listening, found = true, true
	}
	if to.node != "" && protocol == "UDP" {
		found = c.canaryAt(address, string(t.Payload))
		if found && c.CanaryStops && c.restricted(from) {
			clear(c.NodeCanaries)
			found = false
		}
		to.listening = found
	}
	if !found {
		return probe.TimedOut
	}
	if !from.host {
		switch {
		case to.node != "" && to.node == from.node && c.restricted(from):
			// The node of the Pod: Felix decides, not the policies.
			if !c.Unenforced && !c.HostOpen && !c.hostAccepts() {
				return probe.TimedOut
			}
		default:
			other := end{}
			if to.end != nil {
				other = *to.end
			}
			if !c.admits(from, other, to.port, protocol, false) {
				return probe.TimedOut
			}
		}
		if to.end != nil && to.end.path != "" && !c.admits(*to.end, from, to.port, protocol, true) {
			return probe.TimedOut
		}
	}
	if !to.listening {
		return probe.Refused
	}
	return probe.Reached
}

// hostAccepts reports whether Felix is set to accept traffic to its node.
func (c *Cluster) hostAccepts() bool {
	data, _ := json.Marshal(c.objects["/apis/apps/v1/namespaces/kube-system/daemonsets/calico-node"])
	return strings.Contains(string(data), "ACCEPT")
}
