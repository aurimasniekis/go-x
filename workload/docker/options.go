package docker

import (
	"bytes"
	"crypto/x509"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"regexp"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/workload/bootstrap"
	"github.com/aurimasniekis/go-x/workload/isolation"
)

// Engine is how to reach the Engine API.
type Engine struct {
	// URL is the base URL without a version, such as
	// "https://engine.example.com:2376", or "http://docker" for a Client that
	// dials a socket itself.
	URL string
	// Client does the requests, with whatever TLS settings and dialer the
	// engine needs; nil is a default client. Its Timeout, Jar and
	// CheckRedirect are replaced: calls are bounded by contexts and redirects
	// are not followed.
	Client *http.Client
}

// Gateway is the gateway that the relay of every workload connects to: a
// relay.Listener of network/relay.
type Gateway struct {
	// Address is where the containers of the engine reach the listener. It is
	// not a loopback address.
	Address netip.AddrPort
	// ServerName is the name that the certificate of the gateway has to
	// carry; default: the IP address of Address.
	ServerName string
	// RootsPEM are the CA certificates that verify the gateway.
	RootsPEM []byte
}

// The defaults of the options.
const (
	DefaultNamePrefix     = "gox"
	DefaultUplinkNetwork  = "bridge"
	DefaultMinimumVersion = "28.0.0"
	DefaultPreflightTTL   = 10 * time.Minute
	DefaultCheckInterval  = 10 * time.Second
	DefaultReadyTimeout   = 30 * time.Second
	DefaultCallTimeout    = time.Minute
	DefaultLogLimit       = 16 << 20
	DefaultEngineLogSize  = 16 << 20
	DefaultProcessLimit   = 4096
)

// minimumMemory is the least that the engine takes as a memory limit.
const minimumMemory = 6 << 20

// DefaultSubnetPool returns 10.213.0.0/16, the default of [WithSubnetPool].
func DefaultSubnetPool() netip.Prefix {
	return netip.PrefixFrom(netip.AddrFrom4([4]byte{10, 213, 0, 0}), 16)
}

// Platform is an [isolation.Platform] on one Docker Engine.
type Platform struct {
	api      *api
	gateway  Gateway
	binaries bootstrap.BinaryProvider
	config
	seccomp string // the profile of every container of a workload

	mu     sync.Mutex
	taken  map[workload]bool // generations that this Platform prepares or holds
	checks map[string]bool   // validations that run now
	// cached and cachedNoNetwork are the last preflight of each mode.
	cached, cachedNoNetwork *preflight
	epoch                   atomic.Uint64 // raised to drop the cached preflights

	preflightTurn chan struct{} // one preflight at a time
}

// gatewayMode is how a workload that has a gateway reaches it.
func (p *Platform) gatewayMode() netMode {
	if p.socketRelay {
		return viaSocket
	}
	return viaRelay
}

var (
	_ isolation.NoNetworkPlatform = (*Platform)(nil)
	_ isolation.LogFollower       = (*instance)(nil)
)

type config struct {
	// socketRelay is set by [WithSocketRelay].
	socketRelay bool

	prefix    string
	uplink    string
	pool      netip.Prefix
	minimum   version
	sockets32 bool
	// accepted are the guarantees whose reached attempts are accepted.
	accepted     []isolation.Guarantee
	processes    int64
	processesSet bool
	memory       int64
	logSize      int64
	preflightTTL time.Duration
	interval     time.Duration
	readyTimeout time.Duration
	callTimeout  time.Duration
	logLimit     int64
	clock        clock.Clock
	log          *slog.Logger
}

// Option configures a [Platform].
type Option func(*config) error

var prefixPattern = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,39}$`)

// WithNamePrefix begins the names of everything the platform creates, and
// marks what [Platform.Sweep] may remove. Lower case letters, digits and "-",
// at most 40. Default [DefaultNamePrefix]. Programs that share an engine need
// different prefixes.
func WithNamePrefix(prefix string) Option {
	return func(c *config) error {
		if !prefixPattern.MatchString(prefix) {
			return fmt.Errorf("%w: name prefix %q", ErrInvalidOption, clean(prefix))
		}
		c.prefix = prefix
		return nil
	}
}

// WithUplinkNetwork names the network on which the relays, or with
// [WithSocketRelay] the pipes, reach the gateway. It must be a bridge network. Default [DefaultUplinkNetwork].
func WithUplinkNetwork(name string) Option {
	return func(c *config) error {
		if name == "" || name == "host" || name == "none" {
			return fmt.Errorf("%w: uplink network %q", ErrInvalidOption, clean(name))
		}
		c.uplink = name
		return nil
	}
}

// WithSocketRelay gives every workload that has a gateway a network namespace
// without any interface but the loopback. The relay listens there, on
// 127.0.0.1, and reaches the gateway through a Unix socket in a volume; a
// further container, the pipe, carries the bytes from that socket to the
// gateway over the uplink network. It has no token and sees only the TLS
// between the relay and the gateway. Default: an internal network per workload.
//
// A pipe carries at most 512 connections at once, DNS lookups included, and
// closes further ones. The kernel settings net.ipv4.tcp_rmem and
// net.ipv4.tcp_wmem of the pipe's own network namespace bound each of its TCP
// buffers to 256 KiB, and the pipe is limited to 512 MiB of memory where the
// engine can limit memory. An engine that refuses the settings is refused.
//
// With it no network and no subnet is made for a workload, Launch.Subnet is
// refused with [ErrInvalidLaunch], and network.no_host is enforced without a
// waiver. The relay's ports on 127.0.0.1 are taken for the workload: the
// launch's ports and, with Launch.DNS, 53. The names that the gateway allows have to resolve to
// 127.0.0.1, which is what a gateway that answers with the address a query
// arrived at does.
//
// The binary provider has to give a helper binary of workload/bootstrap 0.4.0
// or newer. [Platform.PrepareNoNetwork] is the same with and without it.
func WithSocketRelay() Option {
	return func(c *config) error {
		c.socketRelay = true
		return nil
	}
}

// WithSubnetPool sets the IPv4 range from which the platform takes a /29 for
// each workload network, and for the networks of a preflight. Default
// [DefaultSubnetPool]. Pick one that no network of the engine and no route to
// the gateway uses.
func WithSubnetPool(pool netip.Prefix) Option {
	return func(c *config) error {
		if !pool.IsValid() || !pool.Addr().Is4() || pool.Bits() > 24 {
			return fmt.Errorf("%w: the subnet pool must be IPv4, /24 or larger", ErrInvalidOption)
		}
		c.pool = pool.Masked()
		return nil
	}
}

// WithMinimumVersion sets the oldest engine that is not refused, such as
// "28.0.0", the default. Engines before 28.0.0 do not have the isolated
// gateway mode.
func WithMinimumVersion(v string) Option {
	return func(c *config) error {
		parsed, ok := parseVersion(v)
		if !ok {
			return fmt.Errorf("%w: version %q", ErrInvalidOption, clean(v))
		}
		c.minimum = parsed
		return nil
	}
}

// With32BitSockets lets 32-bit x86 programs that ask for sockets through the
// socketcall system call run with a network: Go programs built for 386, older
// i386 C libraries, Wine. The seccomp profile then is Docker's default one,
// under which such a program can also open a vsock socket, which reaches the
// host of a virtual machine; host.no_vsock is reported missing where the probe
// creates such a socket, and partial elsewhere, and a profile has to waive it.
// Where it is missing, [WithAcceptReached] of it is needed too. Without this
// option socketcall answers ENOSYS.
func With32BitSockets() Option {
	return func(c *config) error {
		c.sockets32 = true
		return nil
	}
}

// acceptable are the guarantees for which [WithAcceptReached] makes sense on a
// Docker Engine. What reaches any other one means that the isolation of the
// engine's networks or containers does not work.
func acceptable() []isolation.Guarantee {
	return []isolation.Guarantee{isolation.NoHost, isolation.NoMetadata, isolation.NoVsock}
}

// WithAcceptReached accepts that an attempt reached what these guarantees
// forbid. A waiver in the profile covers only what could not be shown: a
// workload is refused when an attempt succeeds, also with its guarantee waived.
// With this option and the waiver both, it runs, the finding stays missing and
// Prepare logs a warning (see [WithLogger]).
//
// It takes these; New refuses any other with [ErrInvalidOption]:
//
//   - [isolation.NoHost]: the engine's host answers a socket that is tied to
//     the workload's interface. A workload there can send datagrams to what
//     listens on the host on all addresses, such as a resolver or a log
//     collector; the gateway does not see them and cannot refuse them.
//   - [isolation.NoMetadata]: the engine's host holds a metadata address, and
//     a workload can send datagrams to what listens there.
//   - [isolation.NoVsock]: a vsock socket could be made, as with
//     [With32BitSockets]. It reaches the host of a virtual machine.
func WithAcceptReached(guarantees ...isolation.Guarantee) Option {
	return func(c *config) error {
		for _, g := range guarantees {
			if !slices.Contains(acceptable(), g) {
				return fmt.Errorf("%w: what reaches %q cannot be accepted", ErrInvalidOption, clean(string(g)))
			}
		}
		c.accepted = append(c.accepted, guarantees...)
		return nil
	}
}

// WithProcessLimit bounds the processes and threads of each container of a
// workload, so that a fork bomb does not fill the process table of the
// engine's host. 0 sets no limit. Default [DefaultProcessLimit], which is left
// out, with a warning to the logger, on an engine that cannot limit processes,
// such as a rootless one without cgroups; a limit that is set with this option
// is refused there.
func WithProcessLimit(n int64) Option {
	return func(c *config) error {
		if n < 0 {
			return fmt.Errorf("%w: process limit must not be negative", ErrInvalidOption)
		}
		c.processes, c.processesSet = n, true
		return nil
	}
}

// WithMemoryLimit bounds the memory of the workload's container, without swap
// where the engine can limit swap, so that the workload cannot use up the
// memory of the engine's host. At least 6 MiB; an engine that cannot limit
// memory is refused. Default: no limit.
func WithMemoryLimit(bytes int64) Option {
	return func(c *config) error {
		if bytes < minimumMemory {
			return fmt.Errorf("%w: memory limit must be at least %d bytes", ErrInvalidOption, minimumMemory)
		}
		c.memory = bytes
		return nil
	}
}

// WithEngineLogSize bounds the output that the engine keeps for each container, so
// that endless output does not fill the disk of the engine's host; older
// output is dropped. The platform always sets the json-file log driver, so the
// engine's default driver is not used and the output is not sent elsewhere.
// Default [DefaultEngineLogSize].
func WithEngineLogSize(bytes int64) Option {
	return func(c *config) error {
		if bytes <= 0 {
			return fmt.Errorf("%w: log size must be positive", ErrInvalidOption)
		}
		c.logSize = bytes
		return nil
	}
}

// WithPreflightTTL sets how long Prepare reuses a preflight of the same engine
// and version. Default [DefaultPreflightTTL].
func WithPreflightTTL(d time.Duration) Option {
	return positive("preflight TTL", d, func(c *config) { c.preflightTTL = d })
}

// WithCheckInterval sets how often a prepared or running workload is read back
// again, besides watching the events of the engine. Default
// [DefaultCheckInterval].
func WithCheckInterval(d time.Duration) Option {
	return positive("check interval", d, func(c *config) { c.interval = d })
}

// WithReadyTimeout sets how long Prepare waits for the relay to be accepted by
// the gateway. Default [DefaultReadyTimeout].
func WithReadyTimeout(d time.Duration) Option {
	return positive("ready timeout", d, func(c *config) { c.readyTimeout = d })
}

// WithCallTimeout bounds every call of the Engine API that is not a stream or
// a wait. Default [DefaultCallTimeout].
func WithCallTimeout(d time.Duration) Option {
	return positive("call timeout", d, func(c *config) { c.callTimeout = d })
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

// WithLogLimit bounds how much [isolation.Instance] Logs writes, and how much
// each call of [isolation.LogFollower] FollowLogs writes in total: either
// returns [ErrTooLarge] beyond it. Default [DefaultLogLimit]. What the engine
// keeps is bounded by [WithEngineLogSize].
func WithLogLimit(n int64) Option {
	return func(c *config) error {
		if n <= 0 {
			return fmt.Errorf("%w: log limit must be positive", ErrInvalidOption)
		}
		c.logLimit = n
		return nil
	}
}

// WithClock sets the source of time and timers, for report times, the age of a
// preflight and the renewal of tokens. Default the system clock.
func WithClock(c clock.Clock) Option {
	return func(cfg *config) error {
		if c == nil {
			return fmt.Errorf("%w: nil clock", ErrInvalidOption)
		}
		cfg.clock = c
		return nil
	}
}

// WithLogger logs what happens outside of calls: a broken workload, a relay
// that was started again, a token that could not be renewed. Default: silent.
func WithLogger(l *slog.Logger) Option {
	return func(c *config) error {
		c.log = l
		return nil
	}
}

// New returns a platform on an engine. The relays reach the gateway as
// gateway says, and the helper containers run the binary that binaries has for
// the engine's architecture. It does no I/O and returns [ErrInvalidOption] for
// what it cannot use.
func New(engine Engine, gateway Gateway, binaries bootstrap.BinaryProvider, opts ...Option) (*Platform, error) {
	minimum, _ := parseVersion(DefaultMinimumVersion)
	c := config{
		prefix: DefaultNamePrefix, uplink: DefaultUplinkNetwork, pool: DefaultSubnetPool(),
		minimum: minimum, preflightTTL: DefaultPreflightTTL,
		processes: DefaultProcessLimit, logSize: DefaultEngineLogSize,
		interval: DefaultCheckInterval, readyTimeout: DefaultReadyTimeout,
		callTimeout: DefaultCallTimeout, logLimit: DefaultLogLimit, clock: clock.System(),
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
	if binaries == nil {
		return nil, fmt.Errorf("%w: no binaries", ErrInvalidOption)
	}
	a := gateway.Address.Addr()
	if !gateway.Address.IsValid() || gateway.Address.Port() == 0 || a.IsLoopback() || a.IsUnspecified() || a.Zone() != "" {
		return nil, fmt.Errorf("%w: the gateway needs an address and port that containers can reach", ErrInvalidOption)
	}
	if bytes.Contains(gateway.RootsPEM, []byte("PRIVATE KEY")) || !x509.NewCertPool().AppendCertsFromPEM(gateway.RootsPEM) {
		return nil, fmt.Errorf("%w: the gateway roots must be certificates as PEM, without a key", ErrInvalidOption)
	}
	client, err := newAPI(engine, c.callTimeout)
	if err != nil {
		return nil, err
	}
	profile, err := seccompProfile(c.sockets32)
	if err != nil {
		return nil, err
	}
	gateway.RootsPEM = bytes.Clone(gateway.RootsPEM)
	return &Platform{
		api: client, gateway: gateway, binaries: binaries, config: c, seccomp: profile,
		taken: map[workload]bool{}, checks: map[string]bool{},
		preflightTurn: make(chan struct{}, 1),
	}, nil
}
