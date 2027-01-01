// Package dns is a small DNS server whose answers are decided by a function,
// and a caching [Forwarder] for the program's own lookups.
//
// A [Server] serves UDP with [Server.ServePacket] and TCP with [Server.Serve]
// and asks its [Handler] about every acceptable question. The handler says
// whether the name exists and, if it does, which addresses it has; the server
// builds the A or AAAA records. Every other record type of an existing name has
// no data. Two handlers come with the package: [Arrival], which answers the
// names it is told to accept with the address the query arrived at, and [Zone],
// a fixed table of names with one-label wildcards.
//
// The server is not a resolver and not a general authoritative server: by
// itself it never looks anything up, it has no records other than A and AAAA,
// and its negative answers carry no SOA record, so resolvers have nothing to
// cache them by.
//
// # Looking names up
//
// A [Forwarder], made with [NewForwarder], asks configured recursive resolvers
// and caches what they say within TTL bounds. [Forwarder.LookupNetIP] is its way
// in for a gateway or any other program that connects somewhere itself. It is
// also a Handler, but one that refuses every name unless [WithServedNames] says
// otherwise, so that giving it to a server by mistake lets no client have names
// looked up.
//
// A Forwarder returns private and loopback addresses as it got them. Check the
// address when connecting to it, for example with the netpolicy module.
//
// # What is refused
//
// The handler only sees names of two or more labels made of ASCII letters,
// digits, hyphens and underscores, in lower case without the trailing dot.
// Other names, single-label names, reverse lookups (in-addr.arpa and ip6.arpa)
// and classes other than IN are refused. Messages that are not one well-formed
// query are dropped or answered with an error, and never reach the handler.
//
// Behind destination address translation the server does not see the address a
// client asked; see [Arrival].
//
// # Limits
//
// Each call of ServePacket and Serve has its own query rate and concurrency
// limit, shared by everybody who talks to that socket or listener; Serve also
// limits open connections. See [WithRateLimit], [WithConcurrency],
// [WithMaxConns], [WithIdleTimeout], [WithWriteTimeout] and [WithTimeout].
//
// # Concurrency and zero values
//
// A Server is safe for concurrent use: it may serve any number of sockets and
// listeners at once. Its zero value has no handler and serves nothing
// ([ErrNoHandler]); create one with [NewServer]. Handlers and observers are
// called from several goroutines at once. A Forwarder is safe for concurrent
// use too; its zero value has no resolver ([ErrNoResolver]).
package dns
