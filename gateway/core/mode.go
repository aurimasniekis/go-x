package gateway

import (
	"fmt"
	"strings"
)

// TLSMode says which CONNECT requests the gateway inspects. The zero value is
// TLSRequired. In every mode a tunnel needs an allowing Verdict, and it is
// refused when the Verdict names a Credential or a MaxBody.
type TLSMode uint8

const (
	// TLSRequired inspects every host. A tunnel needs both a configured
	// exception (see [WithTunnelExceptions]) and Verdict.Passthrough. A
	// CONNECT without an exception is not decided as a whole: each request
	// inside is.
	TLSRequired TLSMode = iota
	// TLSSelective decides every CONNECT and lets the Verdict choose:
	// Passthrough tunnels, otherwise the connection is inspected.
	TLSSelective
	// TLSPassthrough forwards every allowed CONNECT encrypted, decided per
	// destination.
	TLSPassthrough
	// TLSDisabled never inspects: a CONNECT is refused unless the Verdict
	// has Passthrough.
	TLSDisabled
)

// String returns "required", "selective", "passthrough" or "disabled".
func (m TLSMode) String() string {
	switch m {
	case TLSRequired:
		return "required"
	case TLSSelective:
		return "selective"
	case TLSPassthrough:
		return "passthrough"
	case TLSDisabled:
		return "disabled"
	}
	return fmt.Sprintf("TLSMode(%d)", uint8(m))
}

// HostList returns a tunnel exception for [WithTunnelExceptions] that matches
// a CONNECT to one of the entries. An entry is "host:port", where host is an
// exact name or address, or "*.example.com" for exactly one more label. It
// returns an error wrapping [ErrInvalidOption] for an entry that is not in
// normal form.
func HostList(entries ...string) (func(Operation) bool, error) {
	type entry struct {
		host string
		port uint16
	}
	list := make([]entry, 0, len(entries))
	for _, e := range entries {
		rest, wild := strings.CutPrefix(e, "*.")
		a, err := parseAuthority(rest, 0)
		if err != nil || a.string(0) != rest || wild && a.ip {
			return nil, fmt.Errorf("%w: host list entry %q", ErrInvalidOption, e)
		}
		host := a.host
		if wild {
			host = "*." + host
		}
		list = append(list, entry{host, a.port})
	}
	return func(op Operation) bool {
		for _, e := range list {
			if e.port == op.Port && matchHost(e.host, op.Host) {
				return true
			}
		}
		return false
	}, nil
}
