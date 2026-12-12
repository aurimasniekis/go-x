// Package httpserver builds [net/http] servers with safe defaults and runs
// several of them as one unit with graceful shutdown.
//
// # Servers
//
// [New] turns a handler and a [Config] into an [http.Server] whose every
// timeout is set: header read, whole request read, response write and
// keep-alive idle, plus a request header size cap. A zero Config field
// takes its package default (the Default* constants) and a negative one
// turns that limit off, so a zero Config is a hardened server. A nil
// handler serves 404 rather than [http.DefaultServeMux].
//
// # Groups
//
// A [Group] runs named servers together, typically a public listener and a
// private management one. [Group.Listen] binds every address up front
// (and [Group.Addr] reports ports chosen for ":0"); [Group.Run] serves until
// its context ends or any server stops, then shuts all of them down within
// one deadline, [Group.ShutdownTimeout]. Failures come back as
// [*ServerError] values joined with [errors.Join].
//
// Run always sets each server's BaseContext: request contexts keep the
// values of Run's context but are not canceled the moment it ends, so
// in-flight requests can finish while the group drains. [Draining] gives
// long-lived handlers a channel that closes when shutdown starts.
//
// # Zero values and concurrency
//
// The zero [Config] and the zero [Group] are ready to use. A Group is safe
// for concurrent use, runs once and must not be copied after first use.
// The package keeps no global state and never logs unless given a
// [log/slog.Logger].
package httpserver
