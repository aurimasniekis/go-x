package gateway

import (
	"fmt"
	"log/slog"
	"net/netip"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/netpolicy"
)

const (
	defaultMaxFlows          = 128
	defaultMaxTotalFlows     = 4096
	defaultMaxBody           = 32 << 20
	defaultMaxAuthenticating = 256
	defaultMaxBuffered       = 1 << 20
	defaultRevalidate        = time.Minute
	defaultSweepDeadline     = 30 * time.Second
	defaultReadHeader        = 30 * time.Second
	defaultDecideTimeout     = 10 * time.Second
	defaultIdleTimeout       = time.Hour
	defaultHeaderTimeout     = 2 * time.Minute
	defaultChallenge         = `Basic realm="gateway"`
	minRevalidate            = time.Second
	sweepWorkers             = 16
)

// Option configures a Gateway.
type Option func(*Gateway) error

// WithAuthenticator sets who establishes client identities. Default: none, and
// every request is refused with status 407.
func WithAuthenticator(a Authenticator) Option {
	return func(g *Gateway) error { g.auth = a; return nil }
}

// WithConnAuthenticator sets who establishes the identity of the connections
// of [Gateway.ServeTransparent]. Default: none, and every such connection is
// closed. The proxy uses [WithAuthenticator] and never this.
func WithConnAuthenticator(a ConnAuthenticator) Option {
	return func(g *Gateway) error { g.connAuth = a; return nil }
}

// WithOpaqueHello lets a transparent TLS connection be tunneled although its
// ClientHello has an encrypted_client_hello (or encrypted_server_name)
// extension, so that the server it asks for may not be the one it names and
// the Decider judged. Default: such a tunnel is refused. Browsers send a dummy
// extension that looks the same, so passthrough for them needs this option.
func WithOpaqueHello() Option {
	return func(g *Gateway) error { g.opaqueHello = true; return nil }
}

// WithDecider sets who decides operations. Default: none, and every request is
// refused.
func WithDecider(d Decider) Option {
	return func(g *Gateway) error { g.decider = d; return nil }
}

// WithCredentials sets what attaches the credential a Verdict names. Default:
// none, and a Verdict that names one is refused. Using a credential also needs
// [WithAudit], or [WithUnauditedCredentials].
func WithCredentials(c Credentials) Option {
	return func(g *Gateway) error { g.credentials = c; return nil }
}

// WithClassifier sets what names operations. Default: none, and
// [Operation.Name] is empty.
func WithClassifier(c Classifier) Option {
	return func(g *Gateway) error { g.classifier = c; return nil }
}

// WithCertificates sets who issues the certificates of inspected connections.
// Default: none, and a connection that should be inspected is refused.
func WithCertificates(c Certificates) Option {
	return func(g *Gateway) error { g.certificates = c; return nil }
}

// WithTLSMode sets which CONNECT requests are inspected. Default:
// [TLSRequired].
func WithTLSMode(m TLSMode) Option {
	return func(g *Gateway) error {
		if m > TLSDisabled {
			return fmt.Errorf("%w: WithTLSMode %s", ErrInvalidOption, m)
		}
		g.mode = m
		return nil
	}
}

// WithTunnelExceptions sets which CONNECT requests, and which transparent and
// forwarded connections, may be tunneled under
// [TLSRequired], for example [HostList]. The Verdict must still have
// Passthrough. The function gets the CONNECT operation and must be safe for
// concurrent use. It is asked again at every re-decision of an open tunnel,
// which is cut when it is no longer excepted. Default: none. It has no effect in the other modes.
func WithTunnelExceptions(excepted func(Operation) bool) Option {
	return func(g *Gateway) error { g.excepted = excepted; return nil }
}

// WithIPLiterals lets the Decider judge requests whose host is an IP address.
// Default: they are refused. The address rules of [WithNetPolicy] apply either
// way.
func WithIPLiterals() Option {
	return func(g *Gateway) error { g.ipLiterals = true; return nil }
}

// WithNetPolicy sets which addresses the gateway may connect to, and which
// certificate authorities it trusts upstream besides the system's. Only the
// AllowPrivate, PrivatePrefixes, AllowPrefixes and ExtraRoots fields count:
// whether a plain http request may go out is the Decider's call (see
// [Operation.Scheme]). The policy is copied, but its slices must not change
// afterwards. Default: the zero Policy, publicly routable addresses only.
func WithNetPolicy(p netpolicy.Policy) Option {
	return func(g *Gateway) error { g.netPolicy = p; return nil }
}

// WithResolver sets how host names are looked up. Default:
// net.DefaultResolver.
func WithResolver(r Resolver) Option {
	return func(g *Gateway) error {
		if r != nil {
			g.resolver = r
		}
		return nil
	}
}

// WithAudit sets the recorder for audit events. Default: none; nothing is
// recorded, and an operation that names a Credential or has
// [Verdict.AuditRequired] is refused with "audit_unavailable".
//
// An allowed operation is recorded before it runs (action "gateway.allow") and
// after it ends ("gateway.end", or "gateway.cancel" when the gateway or the
// client cut it); a refused one of an authenticated client is recorded as
// "gateway.deny". If the first record fails, an operation that uses a
// credential or has [Verdict.AuditRequired] is refused; every other lost record
// is only counted in [Stats.AuditLost]. Events contain the path, never the
// query, headers or body.
func WithAudit(r *audit.Recorder) Option {
	return func(g *Gateway) error { g.audit = r; return nil }
}

// WithUnauditedCredentials lets credentials be used although no recorder is
// configured, so that nothing records their use. It does not lift
// [Verdict.AuditRequired], and it has no effect with [WithAudit]: a record that
// fails still refuses the use.
func WithUnauditedCredentials() Option {
	return func(g *Gateway) error { g.unauditedCredentials = true; return nil }
}

// WithRefusedAddresses names further addresses at which this gateway can be
// reached, which it must never connect to: a load balancer in front of it,
// another instance, a forwarded port. An unspecified IP stands for every
// address of this machine. It adds to what [Gateway.Serving] describes. A
// zero port or an invalid address is an error.
func WithRefusedAddresses(addresses ...netip.AddrPort) Option {
	return func(g *Gateway) error {
		for _, a := range addresses {
			if !a.Addr().IsValid() || a.Port() == 0 {
				return fmt.Errorf("%w: WithRefusedAddresses %s", ErrInvalidOption, a)
			}
			g.self.add(a)
		}
		return nil
	}
}

// WithSweepDeadline bounds how long a re-decision may take to get its turn and
// be answered; a flow that is still undecided then is cut. Default: 30 seconds.
func WithSweepDeadline(d time.Duration) Option {
	return func(g *Gateway) error { return setPositive(&g.sweepDeadline, d, "WithSweepDeadline") }
}

// WithReadHeaderTimeout bounds the wait for the ClientHello of a transparent
// connection, the TLS handshake of an inspected connection and the headers of
// each HTTP/1.1 request on either kind or on a plain transparent one. Default: 30 seconds. It does
// not bound HTTP/2 headers: a connection that stops in the middle of them is
// closed by [WithIdleTimeout]. The limits in front of all that are those of the
// [http.Server] that serves the Gateway.
//
// A refused request whose body is not finished is answered after 5 seconds, or
// after d if that is shorter, and its connection is closed.
func WithReadHeaderTimeout(d time.Duration) Option {
	return func(g *Gateway) error { return setPositive(&g.readHeaderTimeout, d, "WithReadHeaderTimeout") }
}

// WithObserver sets a function that is told how each flow and each refused
// request ended, for metrics. It is called on the request's goroutine, so it
// must be quick and safe for concurrent use. Default: none.
func WithObserver(observe func(Summary)) Option {
	return func(g *Gateway) error { g.observe = observe; return nil }
}

// WithLogger sets the logger for failures of the Authenticator, the Decider,
// credentials, upstreams and the audit sink. Default: silent.
func WithLogger(l *slog.Logger) Option {
	return func(g *Gateway) error {
		if l != nil {
			g.log = l
		}
		return nil
	}
}

// WithClock sets the clock of identity expiry, revalidation and timeouts of
// decisions and tunnels. Network and certificate timeouts use the wall clock.
// Default: clock.System().
func WithClock(c clock.Clock) Option {
	return func(g *Gateway) error {
		if c != nil {
			g.clock = c
		}
		return nil
	}
}

// WithChallenge sets the Proxy-Authenticate header of a 407 response. Default:
// Basic realm="gateway". An empty value sends none.
func WithChallenge(challenge string) Option {
	return func(g *Gateway) error { g.challenge = challenge; return nil }
}

// WithMaxFlows limits the open flows of one identity. A CONNECT is one flow,
// and so is each request inside an inspected connection. A connection of
// [Gateway.ServeTransparent] is one flow from the moment its client is known,
// and each request on it another. Default: 128.
func WithMaxFlows(n int) Option {
	return func(g *Gateway) error { return setPositive(&g.maxFlows, n, "WithMaxFlows") }
}

// WithMaxTotalFlows limits the open flows of all identities. Default: 4096.
func WithMaxTotalFlows(n int) Option {
	return func(g *Gateway) error { return setPositive(&g.maxTotalFlows, n, "WithMaxTotalFlows") }
}

// WithMaxAuthenticating limits the connections of [Gateway.ServeTransparent],
// over all its listeners, that the [ConnAuthenticator] has not answered for
// yet; they are not flows, and no other limit counts them. A connection over
// the limit is closed, observed as "too_many_flows" and not audited. Default:
// 256. It has no effect on the proxy, whose [http.Server] bounds it.
func WithMaxAuthenticating(n int) Option {
	return func(g *Gateway) error { return setPositive(&g.maxAuthenticating, n, "WithMaxAuthenticating") }
}

// WithMaxBody sets the request body limit of a Verdict whose MaxBody is zero.
// Default: 32 MiB.
func WithMaxBody(n int64) Option {
	return func(g *Gateway) error { return setPositive(&g.maxBody, n, "WithMaxBody") }
}

// WithMaxBufferedBody bounds what [Operation.BodyDigest] holds in memory for
// one request, whatever the Decider asks for. Default: 1 MiB.
func WithMaxBufferedBody(n int64) Option {
	return func(g *Gateway) error { return setPositive(&g.maxBuffered, n, "WithMaxBufferedBody") }
}

// WithRevalidate sets the longest an open flow goes on before it is decided
// again. Default: one minute. The least interval is one second.
//
// [Verdict.Revalidate] can only shorten it: a Verdict that asks for a longer
// interval gets this one. That holds for the default too, so an application
// that wants intervals above one minute must set WithRevalidate.
func WithRevalidate(d time.Duration) Option {
	return func(g *Gateway) error {
		if d < minRevalidate {
			return fmt.Errorf("%w: WithRevalidate below %s", ErrInvalidOption, minRevalidate)
		}
		g.revalidate = d
		return nil
	}
}

// WithDecideTimeout sets how long one Decide call may take. Default: 10
// seconds.
func WithDecideTimeout(d time.Duration) Option {
	return func(g *Gateway) error { return setPositive(&g.decideTimeout, d, "WithDecideTimeout") }
}

// WithIdleTimeout closes a tunnel that has carried nothing for d, and an
// inspected connection that has had no request for d. Default: one hour.
func WithIdleTimeout(d time.Duration) Option {
	return func(g *Gateway) error { return setPositive(&g.idleTimeout, d, "WithIdleTimeout") }
}

// WithResponseHeaderTimeout bounds the wait for an upstream's response headers.
// Default: two minutes.
func WithResponseHeaderTimeout(d time.Duration) Option {
	return func(g *Gateway) error { return setPositive(&g.headerTimeout, d, "WithResponseHeaderTimeout") }
}

// WithCredentialHeaders names more request headers that carry a client's own
// credential and are removed like Authorization and Cookie (see
// [Verdict.KeepClientCredentials]).
func WithCredentialHeaders(names ...string) Option {
	return func(g *Gateway) error {
		for _, n := range names {
			if strings.TrimSpace(n) == "" {
				return fmt.Errorf("%w: empty credential header name", ErrInvalidOption)
			}
			g.credentialHeaders = append(g.credentialHeaders, headerKey(n))
		}
		return nil
	}
}

func setPositive[T int | int64 | time.Duration](dst *T, v T, name string) error {
	if v <= 0 {
		return fmt.Errorf("%w: %s must be positive", ErrInvalidOption, name)
	}
	*dst = v
	return nil
}
