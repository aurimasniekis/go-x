package wsserver

import (
	"errors"
	"strconv"
)

// Errors of configuration and tickets.
var (
	// ErrInvalidOption is wrapped by every error for a bad option or argument.
	ErrInvalidOption = errors.New("wsserver: invalid option")
	// ErrInvalidSubject reports a Subject with an empty field.
	ErrInvalidSubject = errors.New("wsserver: invalid subject")
	// ErrTicketRefused reports a ticket that does not admit its bearer,
	// whatever the cause.
	ErrTicketRefused = errors.New("wsserver: ticket refused")
	// ErrTicketNotFound is returned by a TicketStore for a digest it does
	// not hold. Tickets turns it into ErrTicketRefused.
	ErrTicketNotFound = errors.New("wsserver: ticket not found")
	// ErrTooManyTickets reports a full ticket store.
	ErrTooManyTickets = errors.New("wsserver: too many tickets")
)

// Refusals of Server.Accept, besides ErrInvalidOption, ErrInvalidSubject,
// ErrTicketRefused, ErrSessionEnded, ErrGuardFailed and ErrDraining.
var (
	// ErrHandshake reports a request that is not a WebSocket handshake, or a
	// response writer that cannot be hijacked.
	ErrHandshake = errors.New("wsserver: bad handshake")
	// ErrTokenRefused reports a request that carries a bearer token.
	ErrTokenRefused = errors.New("wsserver: bearer token refused")
	// ErrOrigin reports a missing, repeated or foreign Origin header.
	ErrOrigin = errors.New("wsserver: origin refused")
	// ErrNoSession reports a Subject without a user ID or session ID.
	ErrNoSession = errors.New("wsserver: no session")
	// ErrProtocol reports that the client offered none of the protocols.
	ErrProtocol = errors.New("wsserver: no common protocol")
	// ErrTooManyConns reports that a connection limit is reached.
	ErrTooManyConns = errors.New("wsserver: too many connections")
)

// Causes of the end of a connection, returned by Conn.Err, Conn.Read and
// Conn.Send. ErrSessionEnded, ErrGuardFailed and ErrDraining are also
// refusals of Server.Accept. A peer that closed or dropped the connection
// gives a *CloseError.
var (
	// ErrClosed reports that Close was called or the handler returned.
	ErrClosed = errors.New("wsserver: connection closed")
	// ErrSessionEnded reports that the sign-in behind the connection ended.
	ErrSessionEnded = errors.New("wsserver: session ended")
	// ErrGuardFailed reports that the sign-in could not be checked.
	ErrGuardFailed = errors.New("wsserver: session check failed")
	// ErrDraining reports that the server is shutting down.
	ErrDraining = errors.New("wsserver: draining")
	// ErrPingTimeout reports a peer that did not answer a ping in time.
	ErrPingTimeout = errors.New("wsserver: ping timeout")
	// ErrWriteTimeout reports a write that the peer did not accept in time.
	ErrWriteTimeout = errors.New("wsserver: write timeout")
	// ErrMessageTooBig reports that the peer exceeded the read limit.
	ErrMessageTooBig = errors.New("wsserver: message too big")
)

// Errors of sending.
var (
	// ErrQueueFull is returned by Conn.TrySend when the queue has no room.
	ErrQueueFull = errors.New("wsserver: send queue full")
	// ErrMessageTooLarge reports a message larger than its whole queue.
	ErrMessageTooLarge = errors.New("wsserver: message larger than its queue")
)

// statusAbnormal is the close code that stands for a connection lost without
// a close frame. It is never sent.
const statusAbnormal StatusCode = 1006

// CloseError is the cause of the end when the peer closed the connection. A
// connection lost without a close frame has Code 1006.
type CloseError struct {
	Code StatusCode
	// Reason is text chosen by the peer: treat it as untrusted.
	Reason string
}

// Error names the code. It leaves Reason out, because it is untrusted.
func (e *CloseError) Error() string {
	return "wsserver: closed by peer: " + strconv.Itoa(int(e.Code))
}
