package mcpclient

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/modelcontextprotocol/go-sdk/jsonrpc"

	"github.com/aurimasniekis/go-x/netpolicy"
)

// Errors a [Pool] returns, wrapped in an [*Error] that names the server.
// Branch on them with [errors.Is].
var (
	// ErrInvalidOption reports an option [NewPool] or [HTTPTransport]
	// refuses: a nil dial function, a zero or negative limit, a nil clock.
	ErrInvalidOption = errors.New("mcpclient: invalid option")

	// ErrClosed reports use of a [Pool] after [Pool.Close].
	ErrClosed = errors.New("mcpclient: pool closed")

	// ErrInvalidServer reports a [Server] without an ID.
	ErrInvalidServer = errors.New("mcpclient: invalid server")

	// ErrDenied reports a destination the egress policy refuses (see
	// [HTTPTransport]): a blocked address, a refused scheme or a malformed
	// URL.
	ErrDenied = errors.New("mcpclient: destination not allowed")

	// ErrTooLarge reports an upstream response, or a tool result, larger
	// than the configured limit.
	ErrTooLarge = errors.New("mcpclient: response too large")

	// ErrTooManySessions reports that the pool already holds its maximum
	// number of sessions; retry later or close some.
	ErrTooManySessions = errors.New("mcpclient: too many open sessions")

	// ErrBusy reports that the server's concurrent-call slots stayed full
	// until the call's context ended.
	ErrBusy = errors.New("mcpclient: server at its concurrency limit")

	// ErrTimeout reports an upstream server that did not answer before the
	// connect timeout, the call timeout or the caller's deadline.
	ErrTimeout = errors.New("mcpclient: upstream timeout")

	// ErrUnavailable reports an upstream server that could not be reached
	// or broke the connection. The details are only logged.
	ErrUnavailable = errors.New("mcpclient: upstream unavailable")

	// ErrRejected reports a JSON-RPC error the upstream server itself
	// answered with. The message (cut to 500 bytes) is in [Error.Detail].
	ErrRejected = errors.New("mcpclient: upstream rejected the request")

	// ErrUnknownTool reports a tool the server does not offer.
	ErrUnknownTool = errors.New("mcpclient: unknown tool")

	// ErrInvalidArguments reports tool arguments larger than the pool
	// accepts ([MaxArgumentsBytes]).
	ErrInvalidArguments = errors.New("mcpclient: invalid arguments")
)

// Error is what a [Pool] returns for an upstream failure. Its text names the
// server and the kind of failure and never contains addresses, URLs, header
// values or the transport's own error text, so it is safe to show to an
// agent. The underlying error goes to the pool's logger only (see
// [WithLogger]).
//
// Use [errors.As] to read the fields and [errors.Is] with the Err sentinels
// (which Error unwraps to) to branch.
type Error struct {
	// Kind is one of the package's sentinel errors.
	Kind error
	// Server is the server's slug (its ID when it has none).
	Server string
	// Detail is a short sanitized description. For [ErrRejected] it holds the
	// upstream server's own message (cut in length), and for [ErrUnknownTool]
	// a quoted, shortened copy of the caller's tool name: treat both as
	// untrusted text.
	Detail string
}

// Error returns "mcpclient: <server>: <detail>".
func (e *Error) Error() string {
	return "mcpclient: " + e.Server + ": " + e.Detail
}

// Unwrap returns [Error.Kind].
func (e *Error) Unwrap() error { return e.Kind }

func newError(kind error, slug, format string, args ...any) *Error {
	return &Error{Kind: kind, Server: slug, Detail: fmt.Sprintf(format, args...)}
}

// maxRejectedMessage bounds the upstream error text passed on in
// [ErrRejected].
const maxRejectedMessage = 500

// codeRejected is the Go SDK's JSON-RPC code for a message its transport
// could not deliver; it is a transport failure, not an upstream answer.
const codeRejected = -32005

// answered returns the JSON-RPC error the upstream server itself sent.
func answered(err error) (*jsonrpc.Error, bool) {
	var we *jsonrpc.Error
	if errors.As(err, &we) && we.Code != codeRejected {
		return we, true
	}
	return nil, false
}

// sanitize turns whatever the transport or SDK reported into an *Error
// without addresses or internals. A cancellation by the caller is returned
// as the context's own error.
func sanitize(ctx context.Context, slug string, err error) error {
	if _, ok := errors.AsType[*Error](err); ok {
		return err
	}
	switch {
	case errors.Is(err, netpolicy.ErrBlockedAddress), errors.Is(err, netpolicy.ErrScheme), errors.Is(err, netpolicy.ErrInvalidURL):
		return newError(ErrDenied, slug, "the egress policy does not allow its address")
	case errors.Is(err, ErrTooLarge), errors.Is(err, netpolicy.ErrTooLarge):
		return newError(ErrTooLarge, slug, "the response is larger than the gateway allows")
	case errors.Is(ctx.Err(), context.Canceled):
		return fmt.Errorf("mcpclient: %s: %w", slug, ctx.Err())
	case ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded):
		return newError(ErrTimeout, slug, "the upstream server did not answer in time")
	}
	if we, ok := answered(err); ok {
		return newError(ErrRejected, slug, "%s", truncate(we.Message, maxRejectedMessage))
	}
	return newError(ErrUnavailable, slug, "the upstream server is unavailable")
}

// truncate cuts s to at most n bytes on a rune boundary and marks the cut.
func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return strings.TrimSpace(s[:n]) + "…"
}
