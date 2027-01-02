package kubernetes

import (
	"context"
	"maps"
	"net/http"
	"net/netip"
	"slices"

	"github.com/aurimasniekis/go-x/workload/isolation"
)

// API is how to reach the Kubernetes API server.
type API struct {
	// URL is the base URL, such as "https://cluster.example.com:6443".
	URL string
	// Client does the requests, with the TLS settings and credentials of the
	// account; nil is a default client. Its Timeout, Jar and CheckRedirect are
	// replaced: calls are bounded by contexts and redirects are not followed.
	Client *http.Client
}

// Gateway is the application's gateway: ordinary Pods, without another source
// NAT between them and the workloads, which each workload generation reaches
// through a Service of its own.
type Gateway struct {
	// Namespace and Selector name the gateway Pods.
	Namespace string
	Selector  map[string]string
	// FirstPort and LastPort are the target ports, on the gateway Pods, that
	// the platform hands out: one set per workload generation, which tells the
	// generations apart. From 1024 up. A port is reserved in the gateway's
	// namespace under one name for every name prefix, so programs that share
	// that namespace never use a port at the same time.
	FirstPort, LastPort uint16
	// ClosedPort is a port the gateway Pods listen on and no workload may
	// ever reach. It is outside the range. Pods of the control namespace must
	// reach it: it shows that the gate is not looking at a gateway that admits
	// everybody.
	ClosedPort uint16
	// Controller is told which ports serve which generation.
	Controller Controller
}

// Controller is the application's side of its gateway. The platform calls it
// with a context that ends after the call timeout and does not wait longer. A
// method that fails, panics or does not return makes the call that needed it
// fail with [ErrCaller]. Implementations must be safe for concurrent use.
//
// The gateway has to check the source address of every connection against
// [Attachment.Sources], besides the port it arrived at. Open connections
// outlive every change of a network policy, so only the gateway can end them.
type Controller interface {
	// Attach makes the gateway listen on the target ports of a. No source is
	// admitted yet. It may also create the ingress policy of the gateway, see
	// [WithGatewayIngress].
	Attach(ctx context.Context, a Attachment) error
	// Admit makes the gateway accept the ports of a from a.Sources only, which
	// are the addresses of the workload's Pod.
	Admit(ctx context.Context, a Attachment) error
	// Detach stops accepting and closes every connection of the generation.
	// The platform reuses the target ports only after it returned nil. It is
	// called before the Pod is deleted, when the Pod vanished, and by
	// [Platform.Sweep] after a crash, also for a generation the controller
	// does not know; that is no error. Then a.Sources may be empty.
	Detach(ctx context.Context, a Attachment) error
}

// Attachment says which ports of the gateway serve one workload generation.
type Attachment struct {
	ID         string
	Generation int64
	// Ports maps the ports the workload uses to the ports the gateway listens
	// on.
	Ports []Forward
	// Addresses are the addresses of the generation's Service: what the
	// gateway's DNS answers to this workload.
	Addresses []netip.Addr
	// Sources are the addresses of the workload's Pod.
	Sources []netip.Addr
	// Namespace and Labels select the workload's Pod, and nothing else.
	Namespace string
	Labels    map[string]string
}

// Forward is one port of a workload's Service and the target port behind it.
type Forward struct {
	Service uint16 // what the workload connects to
	Target  uint16 // what the gateway listens on, and what policies name
	UDP     bool
}

// Namespaces are where the platform works.
type Namespaces struct {
	// Workload holds the workload Pods and their policies. It must enforce the
	// Pod Security Standard "restricted", and only the platform may write
	// policies, Pods, labels and annotations in it.
	Workload string
	// Control holds the Pods outside every policy that the gate is checked
	// with. It must not be the workload namespace.
	Control string
}

// Peer is an endpoint in a policy.
type Peer struct {
	Namespace string
	Labels    map[string]string
	// TCP and UDP are target ports of the Pods, never ports of a Service: a
	// rule that names a Service port allows nothing.
	TCP, UDP []uint16
}

// Owner is the object that a created object belongs to.
type Owner struct{ APIVersion, Kind, Name, UID string }

// Rules is the whole network access of one workload Pod: these peers, nothing
// else.
type Rules struct {
	Name      string // of the policies of this generation
	Namespace string // of the workload
	// Labels are all labels of the workload's Pod. They select exactly this
	// workload generation.
	Labels map[string]string
	// AddedLabels are the labels that Kubernetes added to the Pod when it was
	// scheduled, the zone and region of its node. The policies do not select
	// by them, but another policy may: Widening has to judge the Pod by Labels
	// and AddedLabels together. Empty before there is a Pod.
	AddedLabels map[string]string
	Egress      []Peer // the gateway only
	// Owner owns what is created in Namespace, PeerOwner what is created in
	// the namespace of the gateway.
	Owner, PeerOwner Owner
}

// The features that [Network.Capabilities] has to report as true. A network
// that cannot read whether one holds reports it as false.
const (
	// FeatureHostDrop: traffic from a Pod to its own node is dropped unless a
	// policy allows it.
	FeatureHostDrop = "host.default_drop"
	// FeatureNoSpoofing: a Pod cannot send with another source address.
	FeatureNoSpoofing = "source.spoofing_disabled"
	// FeatureIPv6: rules are enforced for IPv6 as for IPv4.
	FeatureIPv6 = "ipv6.enforced"
)

// Network is one network plugin. The package calico is the first; an
// application can bring its own, which is then reported as experimental.
// Implementations must be safe for concurrent use.
//
// Every method answers only with what it knows. When something cannot be
// read, because it may not be listed, the server does not answer or it cannot
// be understood, a method returns an error; it never returns "nothing found"
// or nil for it.
type Network interface {
	// Name is the name of the plugin, such as "calico".
	Name() string
	// Capabilities reads versions and configuration. It changes nothing. A
	// feature that is not shown to hold is false.
	Capabilities(ctx context.Context) (isolation.Capabilities, error)
	// Baseline creates or checks the default deny of a workload namespace, in
	// both directions.
	Baseline(ctx context.Context, namespace string) error
	// Apply creates the policy of r before the Pod exists. It returns
	// [ErrInvalidRules] for ports it can tell to be Service ports.
	Apply(ctx context.Context, r Rules) error
	// Verify returns nil only if what Apply created and the default deny are
	// there, exactly as made. Anything else is an error, also when it could
	// not be read.
	Verify(ctx context.Context, r Rules) error
	// Programmed returns nil only with positive evidence that the rules are
	// in force for the Pod with this UID. A plugin without such a signal
	// returns [ErrNoSignal]; the platform then relies on the probe.
	Programmed(ctx context.Context, r Rules, podUID string) error
	// Widening names the other policies that give the Pod of r more than r.
	// A policy that may select the Pod and cannot be judged counts.
	Widening(ctx context.Context, r Rules) ([]string, error)
	// Guard creates the ingress policy of the gateway Pods of r: their ports
	// in r.Egress are reachable from the Pod of r only, and the ports of
	// control from control. It cuts off every other port of those Pods that no
	// other policy admits.
	Guard(ctx context.Context, r Rules, control Peer) error
	// Exposed names what lets anything but the Pod of r reach the ports of
	// r.Egress, including that no ingress policy is in force at all. Empty
	// means that nothing does.
	Exposed(ctx context.Context, r Rules) ([]string, error)
	// Watch calls changed, which does not block, whenever Verify, Widening,
	// Exposed or Capabilities may answer differently, and also when changes
	// may have been missed. It blocks until ctx ends or it cannot watch any
	// more, and returns why. The platform also asks again from time to time,
	// so a plugin that cannot watch may only wait for ctx.
	Watch(ctx context.Context, r Rules, changed func()) error
	// Remove removes what Apply and Guard created for r, and nothing else:
	// what does not carry r.Labels stays. With no Egress[].TCP the ports do
	// not matter. Removing what is gone is no error.
	Remove(ctx context.Context, r Rules) error
}

// podLabels are all labels of the Pod.
func (r Rules) podLabels() map[string]string {
	all := maps.Clone(r.Labels)
	maps.Copy(all, r.AddedLabels)
	return all
}

// clone is r, for code that may keep or change it.
func (r Rules) clone() Rules {
	r.Labels, r.AddedLabels = maps.Clone(r.Labels), maps.Clone(r.AddedLabels)
	r.Egress = slices.Clone(r.Egress)
	for i := range r.Egress {
		r.Egress[i].Labels = maps.Clone(r.Egress[i].Labels)
		r.Egress[i].TCP, r.Egress[i].UDP = slices.Clone(r.Egress[i].TCP), slices.Clone(r.Egress[i].UDP)
	}
	return r
}

// ImageInfo is what the platform cannot read from the cluster about an image.
type ImageInfo struct {
	Target     isolation.Target // what the image is for
	Entrypoint []string         // needed for a Launch with Wrap and no Command
	Command    []string         // the default arguments
}

// Resources are the limits of the workload's container, in Kubernetes
// quantities such as "500m" or "256Mi". An empty one has no limit.
type Resources struct{ CPU, Memory, EphemeralStorage string }
