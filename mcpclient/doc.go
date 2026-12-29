// Package mcpclient is a pooled client gateway for MCP servers: it keeps
// sessions to upstream servers per owner, shares connect attempts, closes
// idle sessions, limits concurrent calls, caps tool lists and results,
// namespaces tool names and returns upstream failures without internals.
//
// # Entry points
//
//   - [NewPool] creates a [Pool] from a [Dial] function that returns the
//     client transport for a [Server]. [HTTPTransport] is the usual result:
//     streamable HTTP through a netpolicy egress policy, with header
//     injection and a response body cap.
//   - [Pool.Tools] lists a server's tools, [Pool.Call] calls one, and
//     [Pool.CloseWhere] and [Pool.Close] end sessions.
//   - [Pool.Serve] re-serves an allowlisted subset of a server as an
//     [mcp.Server], for agents that must not hold the credentials.
//   - [Namespace] and [SplitName] build and split "slug__tool" names, the
//     form in which an agent sees tools of several servers at once.
//
// # Behavior
//
// A session belongs to one [Key] (owner and server) and is never shared
// between owners. Concurrent first uses share one connect attempt, which a
// canceled caller does not abort for the others. A session closes after the
// idle timeout (measured on an injectable clock), after a failure that may
// have broken it, when [Server.Revision] changes, or on request. Calls to a
// server are limited to a number of slots across all owners.
//
// Failures are an [*Error] whose text names the server and the kind and
// contains no addresses, URLs or header values; branch on the Err sentinels
// with [errors.Is]. The underlying errors go to
// the optional [log/slog] logger only, with addresses cut down to scheme,
// host and port.
//
// Who may use which server and tool (grants, approvals, auditing) is the
// caller's job: the pool has no notion of it.
//
// # Zero values and concurrency
//
// Create a [Pool] with [NewPool]; every option has a documented default.
// A Pool is safe for concurrent use. Close on a nil Pool is a no-op.
package mcpclient
