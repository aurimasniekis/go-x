package docker

import (
	"bytes"
	"crypto/x509"
	"fmt"
	"log/slog"
	"net/http"
	"net/netip"
	"regexp"
	"sync"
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
	DefaultNamePrefix       = "gox"
	DefaultUplinkNetwork    = "bridge"
	DefaultMinimumVersion   = "28.0.0"
	DefaultMinimumVMVersion = "29.8.0"
	DefaultPreflightTTL     = 10 * time.Minute
	DefaultCheckInterval    = 10 * time.Second
	DefaultReadyTimeout     = 30 * time.Second
	DefaultCallTimeout      = time.Minute
	DefaultLogLimit         = 16 << 20
)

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

	mu     sync.Mutex
	taken  map[workload]bool // generations that this Platform prepares or holds
	checks map[string]bool   // validations that run now
	cached *preflight

	preflightTurn chan struct{} // one preflight at a time
}

var _ isolation.Platform = (*Platform)(nil)

type config struct {
	prefix       string
	uplink       string
	pool         netip.Prefix
	minimum      version
	minimumVM    version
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

// WithUplinkNetwork names the network on which the relays reach the gateway.
// It must be a bridge network. Default [DefaultUplinkNetwork].
func WithUplinkNetwork(name string) Option {
	return func(c *config) error {
		if name == "" || name == "host" || name == "none" {
			return fmt.Errorf("%w: uplink network %q", ErrInvalidOption, clean(name))
		}
		c.uplink = name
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

// WithMinimumVMVersion sets the oldest engine that gives host.no_vsock in
// full when the engine runs in a virtual machine of Docker Desktop or WSL.
// Default "29.8.0". Raise it, or set it for [WithMinimumVersion], when your
// Linux engine runs in a virtual machine whose host listens on vsock: the
// package cannot see that.
func WithMinimumVMVersion(v string) Option {
	return func(c *config) error {
		parsed, ok := parseVersion(v)
		if !ok {
			return fmt.Errorf("%w: version %q", ErrInvalidOption, clean(v))
		}
		c.minimumVM = parsed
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
	minimumVM, _ := parseVersion(DefaultMinimumVMVersion)
	c := config{
		prefix: DefaultNamePrefix, uplink: DefaultUplinkNetwork, pool: DefaultSubnetPool(),
		minimum: minimum, minimumVM: minimumVM, preflightTTL: DefaultPreflightTTL,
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
	gateway.RootsPEM = bytes.Clone(gateway.RootsPEM)
	return &Platform{
		api: client, gateway: gateway, binaries: binaries, config: c,
		taken: map[workload]bool{}, checks: map[string]bool{},
		preflightTurn: make(chan struct{}, 1),
	}, nil
}
