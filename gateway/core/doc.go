// Package gateway is a forward proxy that identifies each client, decides every
// request, can inspect TLS, attaches credentials and cuts open connections when
// the decision changes. It serves clients that were told to use it and clients
// that know of no proxy.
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
// [Gateway.ServeTransparent] takes the connections of clients that believe they
// talk to the origin: TLS by the name in the ClientHello, plain HTTP by the
// Host header, and ports with one fixed destination. Their identity comes from
// a [ConnAuthenticator]. After the name is known they run the same code as a
// proxy request. A WebSocket upgrade is decided once, needs [Verdict].Upgrade,
// and is then copied.
//
// [Gateway.NewEndpointHandler] serves service endpoints: a path on the gateway
// for one upstream, decided like any request. A [Verdict] can also change
// headers ([HeaderTransform]) and limit the response; bodies are never changed,
// and redirects are never followed.
//
// Every request, stream, tunnel and transparent connection is a flow.
// [Gateway.Invalidate] decides all open flows again, [Gateway.Disconnect] cuts
// the flows of one identity, [Gateway.CutWhere] cuts those an application
// selects, and every decided flow is also decided again at an interval, so a
// lost event only delays revocation.
//
// The main entry points are [New] and [Gateway], and [NewRouteClassifier] to
// name known operations. Package gatewaytest has fakes for tests.
//
// A Gateway is safe for concurrent use. The zero Gateway refuses every request
// and every connection.
package gateway
