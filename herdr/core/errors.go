package core

import (
	"errors"
	"strconv"
	"strings"
)

var (
	// ErrClosed reports that the Client, Stream or Subscription was closed
	// by its owner. Every method of a closed Client returns it, wrapped.
	ErrClosed = errors.New("core: closed")

	// ErrConnectionLost reports that the connection to the core ended
	// without Close: the core stopped, the transport broke or the core
	// sent something unreadable. Pending calls, streams and subscriptions
	// fail with it, wrapped together with the cause. There is no automatic
	// reconnect: dial again and take a fresh snapshot.
	ErrConnectionLost = errors.New("core: connection lost")

	// ErrStreamEnded reports a write to a Stream that the core already
	// ended (see Stream.End): Write, WriteAutomatic, Resize, Focus and
	// SetFacts return it, wrapped together with io.ErrClosedPipe, so
	// errors.Is matches either. Reads report the same end as io.EOF.
	// Attach again for a new stream.
	ErrStreamEnded = errors.New("core: stream ended")

	// ErrUnsupported reports that the connected core does not offer a
	// method or feature: hello did not list it. Typed methods return it,
	// wrapped, without a round trip. It also reports operations this
	// platform cannot do, such as DialSocket on Windows.
	ErrUnsupported = errors.New("core: not supported")

	// ErrProtocol reports a reply or frame that breaks the protocol, such
	// as a hello that did not switch to framed mode, or an event line that
	// is not JSON.
	ErrProtocol = errors.New("core: protocol error")

	// ErrSocketPath reports that the resolved socket path is longer than
	// this system allows for a Unix socket (103 bytes on macOS and the
	// BSDs, 107 on Linux), counting the holder sockets beside it.
	ErrSocketPath = errors.New("core: socket path too long")

	// ErrEndpoint reports an unusable endpoint: an hc-tcp1 record that is
	// malformed or fails its ownership and mode checks, a symbolic link
	// to something other than a socket, or a failed loopback handshake.
	ErrEndpoint = errors.New("core: bad endpoint")

	// ErrNotRunning reports that no core listens at the endpoint. Dial and
	// DialSocket return it when the socket is missing or refuses
	// connections, and DialCommand with WithNoAutostart when the far
	// side has no endpoint. Nothing here starts a core except DialCommand
	// without WithNoAutostart and CLI.StartServer.
	ErrNotRunning = errors.New("core: no core is running")

	// ErrInvalid reports an argument this package rejects before sending
	// anything: a size out of range, a malformed Report, an invalid
	// session or template name.
	ErrInvalid = errors.New("core: invalid argument")
)

// ErrorKind is the stable machine-readable kind of a core error, from
// the error's data.kind. Unknown kinds pass through unchanged.
type ErrorKind string

// Error kinds the core reports, from the API schema and the protocol.
const (
	KindAlreadyAdded          ErrorKind = "already_added"
	KindBlocked               ErrorKind = "blocked"
	KindCancelled             ErrorKind = "cancelled" //nolint:misspell // the core spells the wire value this way
	KindConfig                ErrorKind = "config"
	KindConflict              ErrorKind = "conflict"
	KindDenied                ErrorKind = "denied"
	KindEditFailed            ErrorKind = "edit_failed"
	KindFinished              ErrorKind = "finished"
	KindHCMissing             ErrorKind = "hc_missing"
	KindIncompatible          ErrorKind = "incompatible"
	KindInternal              ErrorKind = "internal"
	KindInvalidParams         ErrorKind = "invalid_params"
	KindInvalidTemplate       ErrorKind = "invalid_template"
	KindIO                    ErrorKind = "io"
	KindLive                  ErrorKind = "live"
	KindMachineUnknown        ErrorKind = "machine_unknown"
	KindNameTaken             ErrorKind = "name_taken"
	KindNeedsFramed           ErrorKind = "needs_framed"
	KindNeedsTarget           ErrorKind = "needs_target"
	KindNeedsUpdate           ErrorKind = "needs_update"
	KindNotFound              ErrorKind = "not_found"
	KindNotText               ErrorKind = "not_text"
	KindSpawnFailed           ErrorKind = "spawn_failed"
	KindStatusMismatch        ErrorKind = "status_mismatch"
	KindUnavailable           ErrorKind = "unavailable"
	KindUnreachable           ErrorKind = "unreachable"
	KindUnsupportedGeneration ErrorKind = "unsupported_generation"
	KindParseError            ErrorKind = "parse_error"
	KindInvalidRequest        ErrorKind = "invalid_request"
	KindUnknownMethod         ErrorKind = "unknown_method"
	KindUsage                 ErrorKind = "usage"
)

// Error is an error reply from the core. Every method that talks to the
// core returns it, as a *Error, when the core refused the call; use
// [errors.As] or [KindOf]. Each method's doc comment lists the kinds the
// core documents for it.
type Error struct {
	// Method is the JSON-RPC method that failed, such as "terminal.get".
	Method string

	// Code is the JSON-RPC error code: -32000 for most kinds, -32602 for
	// invalid_params, -32603 for internal, -32700, -32600 and -32601 for
	// protocol errors.
	Code int

	// Kind is the stable kind, such as KindNotFound.
	Kind ErrorKind

	// Message describes the failure for people.
	Message string

	// Hint suggests what to do next; it may be empty.
	Hint string
}

// Error returns "core: <method>: <kind>: <message>", plus the hint in
// parentheses when there is one.
func (e *Error) Error() string {
	var b strings.Builder
	b.WriteString("core: ")
	if e.Method != "" {
		b.WriteString(e.Method)
		b.WriteString(": ")
	}
	kind := string(e.Kind)
	if kind == "" {
		kind = "code " + strconv.Itoa(e.Code)
	}
	b.WriteString(kind)
	if e.Message != "" {
		b.WriteString(": ")
		b.WriteString(e.Message)
	}
	if e.Hint != "" {
		b.WriteString(" (")
		b.WriteString(e.Hint)
		b.WriteString(")")
	}
	return b.String()
}

// KindOf returns the kind of the first *Error in err's chain, or "" if
// there is none.
func KindOf(err error) ErrorKind {
	if e, ok := errors.AsType[*Error](err); ok {
		return e.Kind
	}
	return ""
}
