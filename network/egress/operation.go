package egress

import (
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"strings"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
)

// ConnectOperation returns the operation of a CONNECT to address, "host:port",
// as a gateway of the explicit proxy gives it to the Decider, to ask
// [Decider.Explain] about a connection. The host is put in lower case without a
// trailing dot, and an IPv6 address, written in brackets, in its short form.
//
// WillInspect is set as the gateway sets it, from the mode of [WithTLSMode] and
// excepted, which is the function given to gateway.WithTunnelExceptions, or nil
// for none. It returns an error wrapping [ErrUnsupported] for an address that a
// gateway would refuse as malformed.
//
// An IP address is built too; a gateway asks about one only with
// gateway.WithIPLiterals.
//
// For another way in, change Entry. A forwarded port
// (gateway.EntryForward) is never inspected: clear WillInspect for it.
func (d *Decider) ConnectOperation(id gateway.Identity, address string, excepted func(gateway.Operation) bool) (gateway.Operation, error) {
	host, port, err := destination(address, 0)
	if err != nil {
		return gateway.Operation{}, err
	}
	op := gateway.Operation{Identity: id, Protocol: gateway.ProtocolConnect, Entry: gateway.EntryProxy, Host: host, Port: port}
	op.WillInspect = d.mode == gateway.TLSRequired && (excepted == nil || !excepted(op))
	return op, nil
}

// RequestOperation returns the operation of one request, such as a GET of
// "https://api.example.com/v1/items?page=2", as a gateway of the explicit proxy
// gives it to the Decider, to ask [Decider.Explain] about it. The host is
// written as [Decider.ConnectOperation] writes it, the port defaults to 80 or
// 443, and an empty path is "/".
//
// The path and the query are not rewritten. A path with a percent sign, an
// empty, "." or ".." segment, or a character that the gateway would encode is
// refused, since the gateway may read it differently or not at all: give such a
// request its Path in the form the gateway sends. Errors wrap [ErrUnsupported]
// and do not repeat the URL, which may hold a credential.
//
// Name and Resource, which a gateway.Classifier sets, are empty. For a
// WebSocket, set Protocol to gateway.ProtocolWebSocket. The result has no
// BodyDigest and no FlowID, which Explain does not need.
func RequestOperation(id gateway.Identity, method, rawURL string) (gateway.Operation, error) {
	fail := func(what string) (gateway.Operation, error) {
		return gateway.Operation{}, fmt.Errorf("%w: %s", ErrUnsupported, what)
	}
	if !isMethod(method) {
		return fail("not a request method")
	}
	scheme, rest, ok := strings.Cut(rawURL, "://")
	standard := uint16(443)
	switch {
	case ok && scheme == "http":
		standard = 80
	case !ok || scheme != "https":
		return fail("the URL has to start with http:// or https://")
	}
	if strings.Contains(rest, "#") {
		return fail("a URL with a fragment")
	}
	address, target := rest, ""
	if i := strings.IndexAny(rest, "/?"); i >= 0 {
		address, target = rest[:i], rest[i:]
	}
	host, port, err := destination(address, standard)
	if err != nil {
		return gateway.Operation{}, err
	}
	path, query, _ := strings.Cut(target, "?")
	if path == "" {
		path = "/"
	}
	if !plainPath(path) {
		return fail("a path that is not in the form the gateway sends")
	}
	if strings.ContainsFunc(query, func(c rune) bool { return c <= ' ' || c >= 0x7f }) {
		return fail("a query with a space or a byte outside ASCII")
	}
	return gateway.Operation{
		Identity: id, Protocol: gateway.ProtocolHTTP, Entry: gateway.EntryProxy, Inspected: true,
		Host: host, Port: port, Scheme: scheme, Method: method, Path: path, Query: query,
	}, nil
}

// destination normalizes "host:port", or "host" where standard is not 0. The
// gateway's own check of a host list entry has the last word.
func destination(address string, standard uint16) (string, uint16, error) {
	fail := fmt.Errorf("%w: not a host and port", ErrUnsupported)
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		if standard == 0 {
			return "", 0, fail
		}
		if host, port, err = net.SplitHostPort(address + ":" + strconv.Itoa(int(standard))); err != nil {
			return "", 0, fail
		}
	}
	bracketed := strings.HasPrefix(address, "[")
	ip, ipErr := netip.ParseAddr(host)
	switch {
	case bracketed && ipErr == nil && ip.Is6():
		host = ip.String()
	case bracketed:
		return "", 0, fail
	default:
		name, ok := hostName(strings.TrimSuffix(host, "."))
		if !ok || strings.Contains(name, "*") {
			return "", 0, fail
		}
		host = name
	}
	if _, err := gateway.HostList(net.JoinHostPort(host, port)); err != nil {
		return "", 0, fail
	}
	number, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return "", 0, fail
	}
	return host, uint16(number), nil
}

// isMethod reports a method of letters and "-" that is not CONNECT.
func isMethod(s string) bool {
	for _, c := range []byte(s) {
		if c != '-' && (c|0x20 < 'a' || c|0x20 > 'z') {
			return false
		}
	}
	return s != "" && !strings.EqualFold(s, "CONNECT")
}

// plainPath reports a path that a gateway sends upstream as it is.
func plainPath(path string) bool {
	if !strings.HasPrefix(path, "/") {
		return false
	}
	for _, c := range []byte(path) {
		switch {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		case strings.IndexByte("-._~/!$&'()*+,;=:@[]", c) >= 0:
		default:
			return false
		}
	}
	segments := strings.Split(path[1:], "/")
	for i, s := range segments {
		if s == "" && i != len(segments)-1 {
			return false
		}
		if s, _, _ = strings.Cut(s, ";"); s == "." || s == ".." {
			return false
		}
	}
	return true
}
