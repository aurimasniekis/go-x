package hooks

import "errors"

// Errors returned by the server and client functions. Test with
// [errors.Is].
var (
	// ErrUnauthorized means the server did not accept the token.
	ErrUnauthorized = errors.New("hooks: unauthorized")
	// ErrNoEnv means the environment lacks the server address or token,
	// as when the command runs outside a registered session.
	ErrNoEnv = errors.New("hooks: relay environment not set")
	// ErrMalformed means a message was not valid JSON of the expected
	// shape.
	ErrMalformed = errors.New("hooks: malformed message")
	// ErrServer means the server reported a failure; the message follows.
	ErrServer = errors.New("hooks: server error")
	// ErrSession means a session name is empty or already registered.
	ErrSession = errors.New("hooks: invalid session")
	// ErrNotServing means a registration needs the server's address and
	// the server has none yet.
	ErrNotServing = errors.New("hooks: server has no address")
	// ErrTooLarge means a message exceeded the size limit.
	ErrTooLarge = errors.New("hooks: message too large")
)
