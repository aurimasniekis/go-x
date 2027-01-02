package docker

import (
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// The errors of this package.
var (
	// ErrInvalidOption reports a bad argument or option of [New].
	ErrInvalidOption = errors.New("docker: invalid option")
	// ErrInvalidLaunch reports an [isolation.Launch] that cannot be used.
	// Prepare returns it before it creates anything, or after it removed what
	// it had created.
	ErrInvalidLaunch = errors.New("docker: invalid launch")
	// ErrExists reports that objects of this workload generation exist
	// already. Prepare returns it and leaves them as they are.
	ErrExists = errors.New("docker: the workload generation exists")
	// ErrState reports a call that the state of an instance does not allow,
	// such as a second Start.
	ErrState = errors.New("docker: not possible in this state")
	// ErrGatewayToken reports that Launch.GatewayToken is nil, failed or gave
	// a token that cannot be used. The cause is not included: it may quote
	// the token.
	ErrGatewayToken = errors.New("docker: no usable gateway token")
	// ErrTooLarge reports a response of the engine over the bound.
	ErrTooLarge = errors.New("docker: response of the engine is too large")
)

var (
	errStream     = errors.New("docker: read logs")
	errRelayEnded = errors.New("docker: the relay ended")
	errPipe       = errors.New("docker: the pipe does not serve")
)

// EngineError is an error answer of the Engine API.
type EngineError struct {
	Op      string // the request, such as "POST /networks/create"
	Status  int    // the HTTP status; 0 for an error inside a stream
	Message string // untrusted text of the engine, shortened, on one line
}

// Error describes the request, the status and the message of the engine.
func (e *EngineError) Error() string {
	return fmt.Sprintf("docker: %s: engine answered %d: %s", e.Op, e.Status, e.Message)
}

// maxText bounds text of the engine or of a container that goes into errors.
const maxText = 300

// clean shortens untrusted text and removes what could forge a log line.
func clean(s string) string {
	s = strings.TrimSpace(s)
	if len(s) > maxText {
		s = s[:maxText] + "..."
	}
	return strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, strings.ToValidUTF8(s, "?"))
}
