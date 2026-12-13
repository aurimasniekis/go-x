package jev

import (
	"errors"
	"fmt"
	"strings"
)

// Sentinel errors. Errors from the service itself are [*core.Error] values
// (see [Client.Decide]); these report mistakes caught before a request is
// sent and answers that do not fit their question.
var (
	// ErrInvalidOption is returned, wrapped, by [New] for an option with a
	// bad value.
	ErrInvalidOption = errors.New("jev: invalid option")
	// ErrInvalidQuestion is returned, wrapped, by [Client.Decide] for a
	// question that cannot be sent: an empty or duplicate name, no
	// questions, too many or empty options, or too many score levels.
	ErrInvalidQuestion = errors.New("jev: invalid question")
	// ErrInvalidState is returned, wrapped, by [Client.Decide] for a state
	// that is empty or cannot be encoded as JSON.
	ErrInvalidState = errors.New("jev: invalid state")
	// ErrNoAnswer is returned, wrapped, by an Answer method when the
	// response holds no answer under the question's name.
	ErrNoAnswer = errors.New("jev: no answer for question")
	// ErrAnswerMismatch is returned, wrapped, by an Answer method when the
	// answer's type does not match the question, or it names a choice the
	// question never offered. It also matches [core.ErrProtocol] through
	// the [*core.Error] it wraps.
	ErrAnswerMismatch = errors.New("jev: answer does not match question")
)

// Issue is one problem the service found in a request, as reported in the
// body of an HTTP 400 or 422 reply.
type Issue struct {
	// Loc is the path to the offending value, such as
	// "body.questions.urgency.score.criteria"; empty when the service gave
	// none.
	Loc string
	// Message explains the problem. It may be shortened with an ellipsis
	// by the service.
	Message string
	// Type is the service's machine-readable code, such as "missing"; it
	// is "max_tokens_exceeded" when the request outgrew the model's
	// context.
	Type string
}

// ValidationError lists what the service rejected in a request. It is the
// [core.Error.Err] of an HTTP 400 or 422 failure: use
//
//	var ve *jev.ValidationError
//	if errors.As(err, &ve) { ... }
//
// A ValidationError is read-only once returned and safe for concurrent
// reads.
type ValidationError struct {
	// Issues are the problems found; a plain-string detail from the
	// service becomes one Issue with only a Message.
	Issues []Issue
}

// Error implements error.
func (e *ValidationError) Error() string {
	parts := make([]string, 0, len(e.Issues))
	for _, i := range e.Issues {
		s := i.Message
		if i.Loc != "" {
			s = i.Loc + ": " + s
		}
		parts = append(parts, s)
	}
	return "jev: request rejected: " + strings.Join(parts, "; ")
}

func questionErr(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalidQuestion, fmt.Sprintf(format, args...))
}
