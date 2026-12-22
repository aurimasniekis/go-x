// Package netpolicy makes outbound HTTP requests to URLs an attacker may
// choose without letting them reach internal services (server-side request
// forgery, SSRF). Use it for OpenID Connect discovery and key sets, OAuth
// client metadata documents, webhooks and link previews.
//
// # Policy
//
// A [Policy] is a small value. The zero Policy allows https only, to
// publicly routable addresses only. It refuses loopback, private (RFC 1918
// and IPv6 unique local), link-local (including cloud metadata at
// 169.254.169.254), shared (CGNAT), unspecified, multicast, reserved,
// documentation and benchmarking addresses, also when they arrive
// disguised as IPv4-mapped, NAT64, 6to4 or Teredo IPv6 addresses. Its fields relax
// one rule each: [Policy.AllowPrivate] for development and tests,
// [Policy.PrivatePrefixes] for only some internal ranges (never link-local
// or cloud metadata), [Policy.AllowPrefixes] for an explicit exception per
// destination, whatever it is,
// [Policy.AllowHTTP] for plain http to chosen hosts, and
// [Policy.ExtraRoots] for private certificate authorities.
//
// # Entry points
//
//   - [Policy.CheckAddr] classifies one IP address.
//   - [Policy.CheckURL] checks a URL's scheme, host, port and user
//     information, and the address of an IP-literal host.
//   - [Policy.Client] returns an *http.Client that checks every address it
//     connects to after DNS resolution, so a name that resolves to an
//     internal address (DNS rebinding) is refused. It uses no proxy,
//     follows no redirects and requires TLS 1.2 or later.
//   - [Policy.StreamingClient] is the same client without a total timeout,
//     for long streams and large transfers.
//   - [Policy.Transport] and [Policy.DialControl] expose the guarded
//     transport and the dial-time check, to build your own client or dialer.
//   - [TrustedEndpoint] builds a Policy for one operator-configured base
//     URL that may be loopback and plain http.
//   - [Policy.Fetch] combines both for the common case: check the URL, GET
//     it, refuse redirects and read a bounded body.
//   - [SameSite] reports whether two URLs share a registrable domain, to
//     keep a provider's advertised endpoints on the provider's own site.
//
// Errors wrap the sentinels [ErrBlockedAddress], [ErrScheme],
// [ErrInvalidURL] and [ErrTooLarge], or are a [*StatusError]. They never
// contain a URL's path, query or user information.
//
// # Concurrency
//
// A Policy is safe for concurrent use as long as its fields are not
// changed while in use. The clients from [Policy.Client] are safe for
// concurrent use; create one per policy and reuse it.
package netpolicy
