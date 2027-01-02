package egress

import (
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
	policy "github.com/aurimasniekis/go-x/policy/core"
)

// The modes of [InspectionSettings].
const (
	// InspectionRequired demands inspection of every host but the exceptions.
	InspectionRequired = "required"
	// InspectionSelective demands nothing: other layers may ask for either.
	InspectionSelective = "selective"
	// InspectionDisabled demands passthrough of every host.
	InspectionDisabled = "disabled"
)

// InspectionSettings is how one level, such as a tenant or a project, wants TLS
// to be handled.
type InspectionSettings struct {
	Mode string // [InspectionRequired], [InspectionSelective] or [InspectionDisabled]
	// Exceptions may be passed through, if a grant asks for it. Only with
	// InspectionRequired.
	Exceptions []Exception
}

// Exception is a destination that may be passed through.
type Exception struct {
	Host string // exact name or address, or "*.example.com" for one more label
	Port uint16
}

// InspectionPolicy returns the policy of one level, for a guard layer. In a
// guard layer it can only restrict: two levels that demand different things
// give no decision, so a level below never weakens one above.
//
// It returns an error wrapping [ErrInvalidOption] for an unknown mode, an
// exception that is not in normal form, or exceptions with another mode than
// InspectionRequired. More exceptions than fit into one expression make
// [Compile] fail.
func InspectionPolicy(id string, s InspectionSettings) (policy.Policy, error) {
	fail := func(what string) (policy.Policy, error) {
		return policy.Policy{}, fmt.Errorf("%w: inspection policy: %s", ErrInvalidOption, what)
	}
	if id == "" {
		return fail("an ID is required")
	}
	if s.Mode != InspectionRequired && len(s.Exceptions) > 0 {
		return fail("exceptions need the required mode")
	}
	demands := func(mode, when string) []policy.Rule {
		return []policy.Rule{{ID: mode, When: when, Result: policy.RuleResult{
			Effect:      policy.EffectAllow,
			Obligations: []policy.Obligation{{Type: ObligationTLS, Parameters: map[string]any{"mode": mode}}},
		}}}
	}
	p := policy.Policy{ID: id}
	switch s.Mode {
	case InspectionSelective:
	case InspectionDisabled:
		p.Rules = demands(TLSPassthrough, "")
	case InspectionRequired:
		var excepted []string
		for _, e := range s.Exceptions {
			expression, ok := exceptionExpression(e)
			if !ok {
				return fail(fmt.Sprintf("exception %q port %d", e.Host, e.Port))
			}
			excepted = append(excepted, expression)
		}
		when := ""
		if len(excepted) > 0 {
			when = "not (" + strings.Join(excepted, " || ") + ")"
		}
		p.Rules = demands(TLSInspect, when)
	default:
		return fail(fmt.Sprintf("mode %q", s.Mode))
	}
	return p, nil
}

// TunnelExceptions returns the gateway's tunnel exceptions for the exceptions
// of the levels, for gateway.WithTunnelExceptions: every destination that any
// level excepts. Give [InspectionPolicy] and this function the same settings,
// so that each destination is written once.
//
// The gateway's list is what its operator fixed in code; it tunnels nothing by
// itself. The rules still decide, and a level that does not except a destination
// still demands its inspection there. The list is the union of all levels, so an
// exception of one tenant also applies to another tenant whose rules ask for a
// tunnel. It returns an error wrapping
// [ErrInvalidOption] for settings [InspectionPolicy] refuses.
func TunnelExceptions(levels ...InspectionSettings) (func(gateway.Operation) bool, error) {
	var entries []string
	for i, s := range levels {
		if _, err := InspectionPolicy("level-"+strconv.Itoa(i), s); err != nil {
			return nil, err
		}
		for _, e := range s.Exceptions {
			entries = append(entries, net.JoinHostPort(e.Host, strconv.Itoa(int(e.Port))))
		}
	}
	list, err := gateway.HostList(entries...)
	if err != nil {
		return nil, fmt.Errorf("%w: tunnel exceptions: %w", ErrInvalidOption, err)
	}
	return list, nil
}

// exceptionExpression matches one exception. The host is checked to hold only
// what can stand in a string literal.
func exceptionExpression(e Exception) (string, bool) {
	if e.Port == 0 {
		return "", false
	}
	port := " && destination.port == " + strconv.Itoa(int(e.Port))
	if ip, err := netip.ParseAddr(e.Host); err == nil {
		// gateway.HostList refuses an IPv4 address written as IPv6, and so does
		// this.
		if ip.Zone() != "" || ip.Is4In6() || ip.String() != e.Host {
			return "", false
		}
		return "(destination.host == " + strconv.Quote(e.Host) + port + ")", true
	}
	name, wild := strings.CutPrefix(e.Host, "*.")
	if normal, ok := hostName(name); !ok || normal != name {
		return "", false
	}
	if wild {
		return "(hostMatches(" + strconv.Quote(e.Host) + ", destination.host)" + port + ")", true
	}
	return "(destination.host == " + strconv.Quote(name) + port + ")", true
}
