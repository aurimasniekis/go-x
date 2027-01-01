package credential

import (
	"errors"
	"fmt"
	"io"

	"github.com/aurimasniekis/go-x/redact"
)

// Errors returned by a [Broker] and its [Broker.Transport]. Match them with
// errors.Is.
var (
	// ErrUnknownRef means the tenant has no binding with that reference.
	ErrUnknownRef = errors.New("credential: unknown reference")
	// ErrInsecure means the request is not https.
	ErrInsecure = errors.New("credential: request is not https")
	// ErrHostNotBound means the binding does not list the request's host.
	ErrHostNotBound = errors.New("credential: host is not bound to the credential")
	// ErrInvalidRequest means the request does not name one destination: it
	// is nil or has no URL, its host is malformed, its Host field names
	// something else than its URL, it uses URL.Opaque or CONNECT, or the
	// scheme changed the destination. It also means a method that is not a
	// token of at most 32 bytes.
	ErrInvalidRequest = errors.New("credential: invalid request")
	// ErrUnavailable means no usable material: the provider failed, timed
	// out, or returned material that has expired.
	ErrUnavailable = errors.New("credential: credential is unavailable")
	// ErrPoolExhausted means that no member of the binding's [Pool] can serve:
	// each is cooling down or its provider failed. Such an error also matches
	// ErrUnavailable and the providers' errors.
	ErrPoolExhausted = errors.New("credential: no pool member is available")
	// ErrScheme means the scheme could not put the material on the request.
	ErrScheme = errors.New("credential: scheme failed")
	// ErrAudit means a use or a [Broker.Replace] could not be recorded, so it
	// was refused.
	ErrAudit = errors.New("credential: audit record failed")
	// ErrRedirect means [Broker.Transport] was asked to follow a redirect.
	ErrRedirect = errors.New("credential: will not follow a redirect")
	// ErrInvalidBinding means [New] or [Broker.Replace] got a binding it
	// cannot use, or [NewPool] got members it cannot use.
	ErrInvalidBinding = errors.New("credential: invalid binding")
	// ErrInvalidOption means [New] or [NewPool] got an option it cannot use.
	ErrInvalidOption = errors.New("credential: invalid option")
)

// brokerError is a refusal. Its text never includes the text of cause, which
// comes from a provider, a scheme or an audit sink and may hold a secret;
// errors.Is and errors.As still reach it. The cause is kept behind a
// redact.Secret so that no fmt verb prints it either.
type brokerError struct {
	kind   error
	msg    string
	causes redact.Secret[[]error]
}

func newError(kind error, detail string, causes ...error) error {
	msg := kind.Error()
	if detail != "" {
		msg += ": " + detail
	}
	return &brokerError{kind: kind, msg: msg, causes: redact.NewSecret(causes)}
}

// Error returns the message, without the text of any cause.
func (e *brokerError) Error() string { return e.msg }

// Format writes the message for every verb: printing the fields instead would
// show the causes.
func (e *brokerError) Format(f fmt.State, verb rune) {
	if verb == 'q' {
		_, _ = fmt.Fprintf(f, "%q", e.msg)
		return
	}
	_, _ = io.WriteString(f, e.msg)
}

// Unwrap returns the sentinel and the causes.
func (e *brokerError) Unwrap() []error {
	out := []error{e.kind}
	for _, c := range e.causes.Reveal() {
		if c != nil {
			out = append(out, c)
		}
	}
	return out
}
