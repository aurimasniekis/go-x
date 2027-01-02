package workload

import (
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/workload/isolation"
)

// redacted stands in place of a secret.
const redacted = "[redacted]"

// maxID is the longest [Spec.ID] in bytes.
const maxID = 128

// NetworkMode says what the workload may reach. There is no open mode.
type NetworkMode string

const (
	// GatewayOnly means that the workload reaches the gateway and nothing else. It is
	// also what the zero value means.
	GatewayOnly NetworkMode = "gateway_only"
	// NoNetwork means that the workload reaches nothing, not even the gateway.
	// The platform has to be an isolation.NoNetworkPlatform; a [Runner]
	// refuses any other with [ErrUnsupported]. The [Access] is not asked: there
	// is no grant, token, bootstrap, trust file or proxy variable. The Spec
	// then has no Policies, a zero Gateway and no "gateway." guarantee in
	// Require.
	NoNetwork NetworkMode = "none"
)

// TLSMode is what the gateway does with TLS, if the policies do not ask for
// more. The Runner passes it to the [Access], which has to make the gateway do
// it.
type TLSMode string

const (
	// TLSRequired means that every TLS connection is inspected, apart from the
	// exceptions of the gateway's own configuration. It is also what the zero
	// value means.
	TLSRequired TLSMode = "required"
	// TLSSelective means that a policy may let a connection pass without inspection.
	TLSSelective TLSMode = "selective"
)

// Spec is an ordinary container image and what it may do. Only Image is
// required.
//
// Printing or logging a Spec leaves out the values of Env. Encoding it does
// not, and neither does logging a struct or a slice that holds one with a
// handler that encodes it, such as slog.JSONHandler.
type Spec struct {
	ID string // default: generated; at most 128 bytes, no control characters
	// Tenant and Labels go to the Access as facts: the application fills them
	// in, never whoever chose the image. Both are UTF-8 without control
	// characters. The same holds for ID and Policies as facts.
	Tenant   string
	Labels   map[string]string
	Image    string            // the image reference, as the platform takes it
	Command  []string          // nil: what the image says
	Env      map[string]string // the workload can read it: no secrets of upstream services
	WorkDir  string            // empty: what the image says
	User     string            // empty: what the image says
	ReadOnly bool              // a root file system that cannot be written

	Isolation Isolation
	Gateway   Gateway
	Policies  []string // names the application's Access understands
}

// Isolation is what the Spec asks of the platform.
type Isolation struct {
	// Network is empty, [GatewayOnly] or [NoNetwork].
	Network NetworkMode
	// Profile may narrow the profile of the Runner.
	//
	// A nil Waive keeps the waivers of the Runner. Any other is the whole list
	// of what this workload does without, also when it is empty: a guarantee
	// that it does not name is demanded. Naming one that the Runner does not
	// waive is [ErrWidens]. Only the names count; the reasons are the Runner's.
	//
	// An empty AllowStates keeps the states of the Runner; any other is the
	// whole list, and a state that the Runner does not allow is [ErrWidens].
	Profile isolation.Profile
	// Require names guarantees that have to hold for this workload, whatever
	// the Runner waives: unlike Profile.Waive it needs no knowledge of the
	// rest of that list. An unknown name is [ErrInvalidSpec].
	Require []isolation.Guarantee
}

// Gateway says how the workload reaches the gateway. The zero value has
// transparent access, DNS and the explicit proxy on, and no further port.
type Gateway struct {
	// NoTransparent: the platform's relay accepts only the port of the explicit
	// proxy and those of Ports, not 80 and 443. It needs the proxy and DNS.
	NoTransparent bool
	// NoDNS: the workload's names are not resolved. The proxy then works only
	// when Grant.ProxyURL holds an address instead of a name.
	NoDNS bool
	// NoProxy: the workload gets no proxy variables and Grant.ProxyURL is not
	// used.
	NoProxy bool
	// TLS is empty, [TLSRequired] or [TLSSelective].
	TLS TLSMode
	// Ports are TCP ports that the workload may use at the gateway besides 80,
	// 443 and the proxy's. The [Access] has to confirm each in Grant.Ports.
	// 0, 53, 80, 443 and a port named twice are [ErrInvalidSpec]. They are
	// allowed with NoTransparent. The platform limits how many it takes. An
	// open port gives no access by itself: the gateway decides what it serves
	// there.
	Ports []uint16
}

// Format implements [fmt.Formatter]: the values of Env are left out.
func (s Spec) Format(f fmt.State, _ rune) {
	_, _ = fmt.Fprintf(f, "workload.Spec{ID:%q Tenant:%q Image:%q Env:%q Policies:%q}",
		s.ID, s.Tenant, s.Image, slices.Sorted(maps.Keys(s.Env)), s.Policies)
}

// LogValue implements [slog.LogValuer]: the values of Env are left out.
func (s Spec) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("id", s.ID), slog.String("tenant", s.Tenant), slog.String("image", s.Image),
		slog.Any("env", slices.Sorted(maps.Keys(s.Env))), slog.Any("policies", s.Policies),
	)
}

// clone returns a Spec that shares nothing with s.
func (s Spec) clone() Spec {
	s.Labels = maps.Clone(s.Labels)
	s.Command = slices.Clone(s.Command)
	s.Env = maps.Clone(s.Env)
	s.Isolation.Profile = cloneProfile(s.Isolation.Profile)
	s.Isolation.Require = slices.Clone(s.Isolation.Require)
	s.Policies = slices.Clone(s.Policies)
	s.Gateway.Ports = slices.Clone(s.Gateway.Ports)
	return s
}

func cloneProfile(p isolation.Profile) isolation.Profile {
	p.Waive = maps.Clone(p.Waive)
	p.AllowStates = slices.Clone(p.AllowStates)
	return p
}

func invalidSpec(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidSpec, fmt.Sprintf(format, args...))
}

// isText reports UTF-8 without control characters.
func isText(s string) bool {
	return utf8.ValidString(s) && !strings.ContainsFunc(s, unicode.IsControl)
}

// check validates what does not need the platform or the Access, fills in the
// modes that were left empty, and returns the profile of the launch.
func (s *Spec) check(base isolation.Profile) (isolation.Profile, error) {
	var none isolation.Profile
	switch {
	case s.Image == "":
		return none, invalidSpec("no image")
	case len(s.ID) > maxID || !isText(s.ID):
		return none, invalidSpec("the ID has to be UTF-8 without control characters, at most %d bytes", maxID)
	case !isText(s.Tenant):
		return none, invalidSpec("the tenant has to be UTF-8 without control characters")
	}
	for name, value := range s.Labels {
		if !isText(name) || !isText(value) {
			return none, invalidSpec("the labels have to be UTF-8 without control characters")
		}
	}
	switch s.Isolation.Network {
	case "", GatewayOnly:
		s.Isolation.Network = GatewayOnly
	case NoNetwork:
		if err := s.checkNoNetwork(); err != nil {
			return none, err
		}
		return s.profile(base)
	default:
		return none, invalidSpec("unknown network mode %q", s.Isolation.Network)
	}
	switch s.Gateway.TLS {
	case "", TLSRequired:
		s.Gateway.TLS = TLSRequired
	case TLSSelective:
	default:
		return none, invalidSpec("unknown TLS mode %q", s.Gateway.TLS)
	}
	if s.Gateway.NoTransparent && (s.Gateway.NoProxy || s.Gateway.NoDNS) {
		return none, invalidSpec("without transparent access the workload needs the proxy and DNS")
	}
	for i, port := range s.Gateway.Ports {
		switch {
		case port == 0 || port == 53 || port == 80 || port == 443:
			return none, invalidSpec("port %d cannot be an extra gateway port", port)
		case slices.Contains(s.Gateway.Ports[:i], port):
			return none, invalidSpec("the gateway port %d is named twice", port)
		}
	}
	return s.profile(base)
}

// checkNoNetwork refuses what speaks of a gateway in a Spec without a network.
// It leaves the Gateway as it is, zero.
func (s *Spec) checkNoNetwork() error {
	g := s.Gateway
	switch {
	case len(s.Policies) > 0:
		return invalidSpec("a workload without a network has no policies")
	case g.NoTransparent || g.NoDNS || g.NoProxy || g.TLS != "" || len(g.Ports) > 0:
		return invalidSpec("a workload without a network has no gateway settings")
	}
	for _, required := range s.Isolation.Require {
		if strings.HasPrefix(string(required), "gateway.") {
			return invalidSpec("a workload without a network cannot require %q", required)
		}
	}
	return nil
}

// profile narrows base by what the Spec says.
func (s *Spec) profile(base isolation.Profile) (isolation.Profile, error) {
	var none isolation.Profile
	out := cloneProfile(base)
	if waive := s.Isolation.Profile.Waive; waive != nil {
		out.Waive = make(map[isolation.Guarantee]string, len(waive))
		for g := range waive {
			reason, ok := base.Waive[g]
			if !ok {
				return none, fmt.Errorf("%w: %w: it waives %q", ErrInvalidSpec, ErrWidens, g)
			}
			out.Waive[g] = reason
		}
	}
	if states := s.Isolation.Profile.AllowStates; len(states) > 0 {
		allowed := base.AllowStates
		if len(allowed) == 0 {
			allowed = []isolation.Support{isolation.Verified, isolation.Unverified}
		}
		for _, state := range states {
			if !slices.Contains(allowed, state) {
				return none, fmt.Errorf("%w: %w: it allows the support state %q", ErrInvalidSpec, ErrWidens, state)
			}
		}
		out.AllowStates = slices.Clone(states)
	}
	for _, g := range s.Isolation.Require {
		if !slices.Contains(isolation.Guarantees(), g) {
			return none, invalidSpec("unknown guarantee %q", g)
		}
		delete(out.Waive, g)
	}
	if len(out.Waive) == 0 {
		out.Waive = nil
	}
	return out, nil
}
