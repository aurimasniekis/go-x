// Package dns is a small DNS server whose answers are decided by a function.
//
// A [Server] serves UDP with [Server.ServePacket] and TCP with [Server.Serve]
// and asks its [Handler] about every acceptable question. The handler says
// whether the name exists and, if it does, which addresses it has; the server
// builds the A or AAAA records. Every other record type of an existing name has
// no data. Two handlers come with the package: [Arrival], which answers the
// names it is told to accept with the address the query arrived at, and [Zone],
// a fixed table of names with one-label wildcards.
//
// The server is not a resolver and not a general authoritative server: it never
// looks anything up, it has no records other than A and AAAA, and its negative
// answers carry no SOA record, so resolvers have nothing to cache them by.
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
// called from several goroutines at once.
package dns
