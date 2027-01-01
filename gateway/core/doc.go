// Package gateway is an explicit forward proxy that identifies each client,
// decides every request, can inspect TLS, attaches credentials and cuts open
// connections when the decision changes.
//
// A [Gateway] is an [http.Handler]. Clients reach it through HTTP_PROXY and
// HTTPS_PROXY. It asks an [Authenticator] who the client is and a [Decider]
// whether the normalized [Operation] may run, and then sends upstream exactly
// what the Operation describes. Without an Authenticator every request is
// refused, without a Decider every authenticated request is refused, and the
// zero [Verdict] refuses.
//
// A CONNECT is inspected or tunneled. Inspected, the gateway terminates TLS
// with a certificate from its [Certificates] and decides each request inside.
// Tunneled, it is copied byte for byte. Either way the CONNECT is decided
// first, for its host and port: nothing is asked of Certificates and nothing is
// sent upstream for a refused one. The default, [TLSRequired], inspects every
// host; see [TLSMode].
// Inspection that fails is refused and never becomes a tunnel. The package
// holds no certificate authority of its own.
//
// Every request, stream and tunnel is a flow. [Gateway.Invalidate] decides all
// open flows again, [Gateway.Disconnect] cuts the flows of one identity, and
// every flow is also decided again at an interval, so a lost event only delays
// revocation.
//
// The main entry points are [New] and [Gateway], and [NewRouteClassifier] to
// name known operations. Package gatewaytest has fakes for tests.
//
// A Gateway is safe for concurrent use. The zero Gateway refuses every
// request.
package gateway
