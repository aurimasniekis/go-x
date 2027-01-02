package gateway

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/netip"
	"strconv"
	"time"
)

const dialTimeout = 30 * time.Second

func portString(p uint16) string { return strconv.Itoa(int(p)) }

// lookup asks the Resolver. net/http dials on a goroutine of its own, where a
// panic would end the process and a runtime.Goexit would leave the request
// waiting, so it is called as the Decider is: apart, and given up on with ctx.
func (g *Gateway) lookup(ctx context.Context, name string) ([]netip.Addr, error) {
	type answer struct {
		addrs []netip.Addr
		err   error
	}
	answered := make(chan answer, 1)
	go func() {
		result := answer{err: errResolverExit}
		defer func() {
			if p := recover(); p != nil {
				result = answer{err: fmt.Errorf("%w (%T)", errResolverPanic, p)}
			}
			answered <- result
		}()
		addrs, err := g.resolver.LookupNetIP(ctx, "ip", name)
		result = answer{addrs, err}
	}()
	select {
	case a := <-answered:
		return a.addrs, a.err
	case <-ctx.Done():
		return nil, fmt.Errorf("gateway: %w", context.Cause(ctx))
	}
}

// dial resolves a name and connects to the first address the policy allows.
// The check runs on the literal address of each connection attempt.
func (g *Gateway) dial(ctx context.Context, network, address string) (net.Conn, error) {
	host, port, err := net.SplitHostPort(address)
	if err != nil {
		return nil, fmt.Errorf("gateway: dial: %w", err)
	}
	n, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return nil, fmt.Errorf("gateway: dial port: %w", err)
	}
	ctx, cancel := context.WithTimeout(ctx, dialTimeout)
	defer cancel()

	var addrs []netip.Addr
	if ip, err := netip.ParseAddr(host); err == nil {
		addrs = []netip.Addr{ip}
	} else if addrs, err = g.lookup(ctx, host+"."); err != nil {
		return nil, fmt.Errorf("gateway: resolve: %w", err)
	}

	dialer := &net.Dialer{Control: g.control()}
	var failed []error
	for _, ip := range addrs {
		c, err := dialer.DialContext(ctx, network, netip.AddrPortFrom(ip.Unmap(), uint16(n)).String())
		if err == nil {
			return c, nil
		}
		failed = append(failed, err)
	}
	if len(failed) == 0 {
		return nil, errNoAddresses
	}
	return nil, errors.Join(failed...)
}
