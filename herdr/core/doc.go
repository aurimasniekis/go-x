// Package core is a client for herdr-core (hc), a terminal runtime for
// coding agents: it starts programs in terminals that outlive their
// callers, reads and types into them, attaches to their raw output,
// follows their status as events, moves files, runs commands and keeps
// small shared JSON documents, on this machine or on machines the core
// has added.
//
// # Connecting
//
// [Dial] connects to the core of this machine, resolving its socket as
// hc does (HC_SOCKET, the config.toml socket key, then the runtime and
// state directories), including the hc-tcp1 loopback endpoint some
// hosts use. [DialSocket] takes a socket path, and [DialCommand] runs
// "herdr-core connect" (or "hc connect") on any hostexec.Host: this
// machine, an SSH host or a container. "hc connect" starts a core when
// none is running; [WithNoAutostart] makes DialCommand fail with
// [ErrNotRunning] instead. [NewClient] speaks the protocol over any
// connection.
//
// A [Client] multiplexes JSON-RPC calls, attach streams and event
// subscriptions over one connection. Its methods map one to one onto
// the API methods (Run is terminal.run, Subscribe is events.subscribe,
// and so on); [Client.Call] reaches any method by name. Methods the
// core does not offer fail with [ErrUnsupported] before anything is
// sent. Canceling a call's context sends $/cancelRequest.
//
// # Terminals, streams and events
//
// [Client.Run] starts a program; [Client.Send], [Client.Keys] and
// [Client.Interrupt] type into it; [Client.Read] returns its screen and
// [Client.Wait] waits for its status, output or exit. [Client.Attach]
// returns a [Stream], an io.ReadWriter over the terminal's raw output
// and input with flow control. [Client.Subscribe] returns a
// [Subscription] of [Event] values; a [View] applies them to the
// snapshot to keep a current list of terminals.
//
// [Chunk.Repaint] marks output that replaces the whole screen: the first
// paint, and a replacement paint after a resize notice, which with
// resize notifications includes the fresh paint a reader that fell too
// far behind gets instead of the backlog.
//
// # Testing
//
// Package coretest is an in-memory herdr-core that speaks the real
// protocol to a Client over a pipe, with terminals the test plays:
// status, screen, output and exit.
//
// # Running and configuring cores
//
// [CLI] runs the hc commands that have no API method, such as starting
// a core. [Home] is an isolated session (its own config, state and
// socket) for tests and sandboxes; [Config] and [Template] write
// config.toml and templates. [Report] writes and parses the OSC 7501
// status reports agents print so herdr-core knows their state.
//
// # Errors
//
// Errors the core returns are [*Error] values with an [ErrorKind];
// [KindOf] extracts the kind. Connection failures wrap
// [ErrConnectionLost], calls after Close wrap [ErrClosed], writes to a
// stream the core ended wrap [ErrStreamEnded], and bad arguments caught
// before sending wrap [ErrInvalid].
//
// # Experimental API
//
// Methods and fields marked "Experimental:" (device networks, machine
// access, size control) follow herdr-core features that are unreleased
// or undocumented upstream; they may change in any release.
//
// # Concurrency and zero values
//
// A Client is safe for concurrent use. A Stream takes one reader and
// any number of writers; a Subscription takes one reader. A View is not
// safe for concurrent use. There is no automatic reconnect: when
// [Client.Done] is closed, dial again.
//
// Request types are plain values whose zero fields are left out of the
// request, so the core's defaults apply. The package keeps no global
// state and logs only to a logger given with [WithLogger].
package core
