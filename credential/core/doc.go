// Package credential attaches a secret, chosen by a reference, to an outgoing
// HTTP request, and only for the hosts that secret is bound to. Code that
// decides which credential a request may use handles references such as
// "github/readonly"; the secret goes from a [Provider] onto the request, and
// no method of this package returns it.
//
// A [Binding] ties a tenant and a reference to its hosts, a [Scheme] ([Bearer],
// [Basic], [Header] or your own) and a [Provider] ([Static], [Env], [File] or
// [Func]). A [Broker] holds the bindings: [Broker.Attach] serves code that
// sends the request itself, such as a proxy, and [Broker.Transport] is an
// http.RoundTripper for a client. [Broker.Replace] swaps all bindings at
// once.
//
// A binding can hold a [Pool] of credentials in place of one provider. Each
// request gets one member; one the upstream refused or limited cools down, and
// the broker does not send a request again because of that (the base transport
// may, see [Broker.Transport]).
//
// The host binding is checked on the request's URL: https only (see
// [WithLoopbackHTTP] for tests), a host in [Binding.Hosts], and a Host field
// that names the same destination. TLS verification and dialing belong to the
// transport that sends the request, and a bound host that echoes request
// headers gives the secret to whoever reads the response. See the security
// guide for all limits.
//
// The zero [Broker] has no bindings and refuses everything; [New] creates a
// usable one. A Broker, the built-in providers and the built-in schemes are
// safe for concurrent use. A Broker starts one goroutine for each provider
// call, which ends when the provider returns.
package credential
