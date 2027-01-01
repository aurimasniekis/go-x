package dns

import (
	"context"
	"net/netip"
	"time"
)

// DefaultTTL is the TTL of an [Answer] that does not set one.
const DefaultTTL = 5 * time.Second

// Query is one normalized question.
type Query struct {
	// Name is the name asked for, in lower case ASCII without the trailing dot.
	Name string
	// Type is the record type, such as 1 (A) or 28 (AAAA).
	Type uint16
	// Local is the local address of the socket or connection. It identifies the
	// asker only if each client has its own and no other client can reach it.
	Local netip.AddrPort
	// Remote is where the query came from.
	Remote netip.AddrPort
}

// Kind is what to answer. The zero Kind refuses.
type Kind uint8

const (
	// NameError says the name does not exist (NXDOMAIN).
	NameError Kind = iota
	// NoData says the name exists and has no record of this type.
	NoData
	// Addresses answers with [Answer.Addrs].
	Addresses
)

// Answer is the reply to a [Query]. A records come from the IPv4 entries of
// Addrs, AAAA records from the IPv6 entries; any other type is answered with no
// data. IPv4-mapped IPv6 addresses count as IPv4, zones are dropped and invalid
// addresses are skipped.
type Answer struct {
	Kind  Kind
	Addrs []netip.Addr
	// TTL is how long the answer may be cached, in whole seconds, rounded up.
	// Zero means [DefaultTTL]; a negative TTL is sent as zero.
	TTL time.Duration
}

// Handler answers queries. An error, a panic, a Kind the package does not
// define or a return after the context ended becomes SERVFAIL. A Handler must be
// safe for concurrent use and return when ctx ends: until it returns, it counts
// against the concurrency limit and keeps [Server.ServePacket] and
// [Server.Serve] from returning.
type Handler interface {
	Resolve(ctx context.Context, q Query) (Answer, error)
}

// HandlerFunc is a function used as a [Handler].
type HandlerFunc func(ctx context.Context, q Query) (Answer, error)

// Resolve calls f.
func (f HandlerFunc) Resolve(ctx context.Context, q Query) (Answer, error) { return f(ctx, q) }
