// Package gatewaytest has fakes for testing code that uses a gateway: a
// [Decider] that records what it is asked, an [Authenticator] for fixed users,
// a throwaway certificate authority ([CA]), an [Upstream] server on loopback
// with host names of its own, a proxy [Server] with clients, and [Run], the
// conformance suite of a gateway.Classifier.
//
// They are for tests only: the CA key lives in memory and the Upstream allows
// connections to loopback. Every type is safe for concurrent use.
package gatewaytest
