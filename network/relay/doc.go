// Package relay carries connections from an isolated network to a remote
// listener, and keeps the address each of them was opened to.
//
// A workload on a network without a route anywhere still has to reach one
// gateway. [Run] is the trusted process next to it: it accepts TCP on the
// configured ports (and, optionally, DNS) and opens one TLS 1.3 connection to
// the gateway for every accepted stream. [Listener] is the gateway side: it
// hands out each stream as a [Conn] whose LocalAddr is what the workload
// connected to.
//
// # Trust
//
// The gateway authenticates a stream by its token. The address in LocalAddr is
// what the relay says it is: the listener cannot check it, and trusts it
// because it trusts the holder of the token. The relay vouches for the address,
// so whoever holds a token can claim any address. Keep the token in the relay,
// away from the workload.
//
// Run serves one interface, the one that holds the listen address; see
// ClientConfig.ListenStream for what that rests on.
//
// # Wire format
//
// After the TLS 1.3 handshake the relay sends one frame of at most 4096 bytes,
// integers big endian:
//
//	2 bytes  length of what follows
//	1 byte   version, 1
//	1 byte   service, see Service
//	1 byte   address length, 4 or 16
//	n bytes  local address
//	2 bytes  local port
//	rest     token, 1 to MaxTokenLength bytes
//
// The listener answers with one byte, 1 to accept and 0 to refuse. Plain bytes
// follow, in both directions. A [DNS] stream carries DNS messages with
// two-byte lengths, as in DNS over TCP (RFC 1035, 4.2.2). Each direction ends
// with a TLS close_notify, so either side can half-close.
//
// # Zero values and concurrency
//
// The zero ClientConfig, Listener and Conn are not usable: build a Listener
// with [NewListener]. Run may be called several times with different
// addresses. A Listener and the listeners it returns are safe for concurrent
// use, and a Conn is as safe as any net.Conn.
package relay
