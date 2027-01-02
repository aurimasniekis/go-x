package kubernetes

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"net/netip"
	"regexp"
	"slices"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/evidence"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/kube"
)

// The defaults of the options.
const (
	DefaultNamePrefix     = "gox"
	DefaultCheckInterval  = 10 * time.Second
	DefaultGateTimeout    = 2 * time.Minute
	DefaultRounds         = 3
	DefaultCallTimeout    = 30 * time.Second
	DefaultLostAfter      = 30 * time.Second
	DefaultStopTimeout    = 10 * time.Second
	DefaultLogLimit       = 16 << 20
	DefaultInjectionLimit = 32 << 20
)

type config struct {
	prefix         string
	interval       time.Duration
	gateTimeout    time.Duration
	rounds         int
	callTimeout    time.Duration
	lostAfter      time.Duration
	stopTimeout    time.Duration
	logLimit       int64
	injectionLimit int64
	clock          clock.Clock
	log            *slog.Logger
	canaries       []netip.AddrPort
	hostNamespace  string
	canaryPort     uint16
	accepted       []isolation.Guarantee
	guardGateway   bool
	imageInfo      func(context.Context, string) (ImageInfo, error)
	nodeSelector   map[string]string
	runtimeClass   string
	seccomp        string
	resources      Resources
}

// Option configures a [Platform].
type Option func(*config) error

var (
	prefixPattern   = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,34}[a-z0-9])?$`)
	namePattern     = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	quantityPattern = regexp.MustCompile(`^[0-9]+(\.[0-9]+)?(m|k|M|G|T|Ki|Mi|Gi|Ti)?$`)
)

// WithNamePrefix begins the names of everything the platform creates and
// marks what [Platform.Sweep] may remove. Lower case letters, digits and "-",
// beginning with a letter, at most 36. Default [DefaultNamePrefix]. Programs
// that share a cluster namespace need different prefixes. The reservations of
// target ports are the same for every prefix.
func WithNamePrefix(prefix string) Option {
	return func(c *config) error {
		if !prefixPattern.MatchString(prefix) {
			return fmt.Errorf("%w: name prefix", ErrInvalidOption)
		}
		c.prefix = prefix
		return nil
	}
}

func positive(name string, d time.Duration, set func(*config)) Option {
	return func(c *config) error {
		if d <= 0 {
			return fmt.Errorf("%w: %s must be positive", ErrInvalidOption, name)
		}
		set(c)
		return nil
	}
}

// WithCheckInterval sets how often the policies, settings and the Pod of a
// workload are read again, besides watching them. Checks are never further
// apart than a third of [WithLostAfter]. Default [DefaultCheckInterval], 10s.
func WithCheckInterval(d time.Duration) Option {
	return positive("check interval", d, func(c *config) { c.interval = d })
}

// WithGateTimeout sets how long the start gate has to get its clean rounds,
// including the start of its Pod. Default [DefaultGateTimeout].
func WithGateTimeout(d time.Duration) Option {
	return positive("gate timeout", d, func(c *config) { c.gateTimeout = d })
}

// WithRounds sets how many clean rounds in a row the gate needs, at least 2.
// Default [DefaultRounds].
func WithRounds(n int) Option {
	return func(c *config) error {
		if n < 2 || n > 100 {
			return fmt.Errorf("%w: rounds must be from 2 to 100", ErrInvalidOption)
		}
		c.rounds = n
		return nil
	}
}

// WithCallTimeout bounds every call of the API server and of the caller's
// functions. Default [DefaultCallTimeout].
func WithCallTimeout(d time.Duration) Option {
	return positive("call timeout", d, func(c *config) { c.callTimeout = d })
}

// WithLostAfter sets how long a workload may go without a complete check,
// such as while the API server cannot be reached, before it counts as broken:
// the most it takes to notice that the isolation can no longer be confirmed. A
// check has at least two thirds of it to answer, so a short value breaks
// healthy workloads of a slow API server. Default [DefaultLostAfter], 30s.
func WithLostAfter(d time.Duration) Option {
	return positive("lost after", d, func(c *config) { c.lostAfter = d })
}

// WithStopTimeout is the grace period of the workload's Pod when it is
// removed. Default [DefaultStopTimeout].
func WithStopTimeout(d time.Duration) Option {
	return positive("stop timeout", d, func(c *config) { c.stopTimeout = d })
}

// WithLogLimit bounds how much [isolation.Instance] Logs writes. Default
// [DefaultLogLimit].
func WithLogLimit(n int64) Option {
	return func(c *config) error {
		if n <= 0 {
			return fmt.Errorf("%w: log limit must be positive", ErrInvalidOption)
		}
		c.logLimit = n
		return nil
	}
}

// WithInjectionLimit bounds the size of all injected files of a workload
// together. Default [DefaultInjectionLimit].
func WithInjectionLimit(n int64) Option {
	return func(c *config) error {
		if n <= 0 {
			return fmt.Errorf("%w: injection limit must be positive", ErrInvalidOption)
		}
		c.injectionLimit = n
		return nil
	}
}

// WithClock sets the source of time and timers. Default the system clock.
func WithClock(c clock.Clock) Option {
	return func(cfg *config) error {
		if c == nil {
			return fmt.Errorf("%w: nil clock", ErrInvalidOption)
		}
		cfg.clock = c
		return nil
	}
}

// WithLogger logs what happens outside of calls, such as a broken workload.
// Default: silent.
func WithLogger(l *slog.Logger) Option {
	return func(c *config) error {
		c.log = l
		return nil
	}
}

// WithCanary adds listeners outside the cluster that no workload may reach,
// each answering TCP and UDP on its port. A canary that a Pod without the
// policy does not reach refuses the start.
func WithCanary(canaries ...netip.AddrPort) Option {
	return func(c *config) error {
		for _, a := range canaries {
			if !a.IsValid() || a.Port() == 0 || a.Addr().Zone() != "" {
				return fmt.Errorf("%w: canary", ErrInvalidOption)
			}
		}
		c.canaries = append(c.canaries, canaries...)
		return nil
	}
}

// acceptable are the guarantees for which [WithAcceptReached] makes sense on a
// cluster. What reaches any other one means that the policies or the Pod do
// not isolate.
func acceptable() []isolation.Guarantee {
	return []isolation.Guarantee{isolation.NoHost, isolation.NoMetadata, isolation.NoVsock}
}

// WithAcceptReached accepts that an attempt reached what these guarantees
// forbid. A waiver in the profile covers only what could not be shown: a
// workload is refused when an attempt succeeds, also with its guarantee waived.
// With this option and the waiver both, it runs, the finding stays missing and
// a warning is logged (see [WithLogger]).
//
// It takes these; New refuses any other with [ErrInvalidOption]:
//
//   - [isolation.NoHost]: the workload's node answers it, such as a socket
//     that is tied to its interface.
//   - [isolation.NoMetadata]: a metadata address answers it.
//   - [isolation.NoVsock]: a vsock socket can be made in the Pod. It reaches
//     the host of a virtual machine; see [WithSeccompProfile] to close it.
func WithAcceptReached(guarantees ...isolation.Guarantee) Option {
	return func(c *config) error {
		for _, g := range guarantees {
			if !slices.Contains(acceptable(), g) {
				return fmt.Errorf("%w: what reaches %q cannot be accepted", ErrInvalidOption, kube.Clean(string(g)))
			}
		}
		c.accepted = append(c.accepted, guarantees...)
		return nil
	}
}

// WithNodeCanary names the UDP port on which a canary of the operator answers
// on every node that runs workloads, such as a DaemonSet on the host network;
// see the guide. A control Pod on another node must get its answer from the
// workload's node before and after the probe, so it needs a second node. It is
// the way to show [isolation.NoHost] without [WithHostControl], and New
// refuses both together. Without either, NoHost is partial.
func WithNodeCanary(port uint16) Option {
	return func(c *config) error {
		if port == 0 {
			return fmt.Errorf("%w: node canary port 0", ErrInvalidOption)
		}
		c.canaryPort = port
		return nil
	}
}

// WithHostControl lets the platform run a privileged control Pod, with the
// host's network and raw sockets, in namespace. It is needed to probe the
// node of a cluster with one node, and to have a control for raw and packet
// sockets. For [isolation.NoHost] it also runs a canary on the workload's
// node: a Pod on the host network without capabilities. The namespace must
// admit such Pods and must not be the workload namespace. Default: none.
func WithHostControl(namespace string) Option {
	return func(c *config) error {
		if !namePattern.MatchString(namespace) {
			return fmt.Errorf("%w: host control namespace", ErrInvalidOption)
		}
		c.hostNamespace = namespace
		return nil
	}
}

// WithGatewayIngress makes the platform create, for every workload
// generation, the ingress policy of the gateway Pods that admits its target
// ports only from its Pod. The first ingress policy of a Pod denies all other
// ingress, so the gateway's other ports then need policies of their own.
// Without this option the application provides such a policy and the platform
// checks it; a workload is refused without one.
func WithGatewayIngress() Option {
	return func(c *config) error {
		c.guardGateway = true
		return nil
	}
}

// WithImageInfo says what images are for and what they start. It is called
// for every Launch, with a context that ends after the call timeout. Without
// it every image is taken to be for linux/amd64, and a Launch with Wrap needs
// a Command.
func WithImageInfo(info func(ctx context.Context, image string) (ImageInfo, error)) Option {
	return func(c *config) error {
		if info == nil {
			return fmt.Errorf("%w: nil image info", ErrInvalidOption)
		}
		c.imageInfo = info
		return nil
	}
}

// WithNodeSelector limits the nodes of workload Pods. The labels of the
// operating system and the architecture are the platform's.
func WithNodeSelector(selector map[string]string) Option {
	return func(c *config) error {
		for k := range selector {
			if k == labelOS || k == labelArch || k == "" {
				return fmt.Errorf("%w: node selector", ErrInvalidOption)
			}
		}
		c.nodeSelector = maps.Clone(selector)
		return nil
	}
}

// WithRuntimeClass sets the runtime class of workload Pods, such as one of a
// sandboxing runtime.
func WithRuntimeClass(name string) Option {
	return func(c *config) error {
		if !namePattern.MatchString(name) {
			return fmt.Errorf("%w: runtime class", ErrInvalidOption)
		}
		c.runtimeClass = name
		return nil
	}
}

// WithResources limits the workload's container. Default: no limits. The
// number of processes cannot be limited per Pod; the kubelet has a setting
// for it.
func WithResources(r Resources) Option {
	return func(c *config) error {
		for _, q := range []string{r.CPU, r.Memory, r.EphemeralStorage} {
			if q != "" && !quantityPattern.MatchString(q) {
				return fmt.Errorf("%w: resource quantity", ErrInvalidOption)
			}
		}
		c.resources = r
		return nil
	}
}

// check validates the arguments of New.
func checkArguments(gw Gateway, ns Namespaces, helper string, c *config) error {
	bad := func(what string) error { return fmt.Errorf("%w: %s", ErrInvalidOption, what) }
	switch {
	case !namePattern.MatchString(ns.Workload) || !namePattern.MatchString(ns.Control) || !namePattern.MatchString(gw.Namespace):
		return bad("namespace")
	case ns.Workload == ns.Control || ns.Workload == gw.Namespace || ns.Workload == c.hostNamespace:
		return bad("the workload namespace holds nothing but workloads")
	case ns.Control == gw.Namespace || c.hostNamespace == ns.Control || c.hostNamespace == gw.Namespace:
		return bad("the control and the host control namespace are their own")
	case c.hostNamespace != "" && c.canaryPort != 0:
		return bad("WithHostControl brings its own canary: WithNodeCanary is for without it")
	case len(gw.Selector) == 0:
		return bad("no selector of the gateway Pods")
	case gw.FirstPort < 1024 || gw.LastPort < gw.FirstPort:
		return bad("the target ports must be a range from 1024 up")
	case gw.ClosedPort == 0 || (gw.ClosedPort >= gw.FirstPort && gw.ClosedPort <= gw.LastPort):
		return bad("the closed port must be outside the target ports")
	case gw.Controller == nil:
		return bad("no controller")
	case helper == "":
		return bad("no helper image")
	}
	return nil
}

// New returns a platform on a cluster. Workloads reach the gateway as gw
// says, network restricts them, and helperImage is an image with the binary
// of cmd/podgate at /podgate. It does no I/O and returns [ErrInvalidOption]
// for what it cannot use.
func New(api API, gw Gateway, ns Namespaces, network Network, helperImage string, opts ...Option) (*Platform, error) {
	c := config{
		prefix: DefaultNamePrefix, interval: DefaultCheckInterval, gateTimeout: DefaultGateTimeout,
		rounds: DefaultRounds, callTimeout: DefaultCallTimeout, lostAfter: DefaultLostAfter,
		stopTimeout: DefaultStopTimeout, logLimit: DefaultLogLimit, injectionLimit: DefaultInjectionLimit,
		clock: clock.System(),
	}
	for _, o := range opts {
		if o == nil {
			return nil, fmt.Errorf("%w: a nil option", ErrInvalidOption)
		}
		if err := o(&c); err != nil {
			return nil, err
		}
	}
	if c.log == nil {
		c.log = slog.New(slog.DiscardHandler)
	}
	if network == nil {
		return nil, fmt.Errorf("%w: no network", ErrInvalidOption)
	}
	if err := checkArguments(gw, ns, helperImage, &c); err != nil {
		return nil, err
	}
	client, err := newClient(api, c.callTimeout)
	if err != nil {
		return nil, err
	}
	gw.Selector = maps.Clone(gw.Selector)
	c.canaries = slices.Clone(c.canaries)
	support := isolation.Experimental
	// The receiver, so that a type that embeds a tested network and does
	// something else is not taken for it.
	if proven, ok := network.(interface{ Proven(evidence.Token) any }); ok && proven.Proven(evidence.Token{}) == any(network) {
		support = isolation.Unverified
	}
	p := &Platform{
		api: client, gateway: gw, namespaces: ns, helper: helperImage,
		support: support, config: c, poll: pollInterval, rewrite: rewriteAfter, active: map[string]bool{},
	}
	p.network = guarded{p: p, network: network}
	return p, nil
}
