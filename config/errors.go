package config

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Sentinel errors. Load reports problems in an [*Error]; each [Problem]
// wraps one of these (or the underlying I/O error), so callers can branch
// with [errors.Is] on the error Load returns.
var (
	// ErrUnknownKey marks a key in the YAML file, or a flag, that the
	// configuration type does not have.
	ErrUnknownKey = errors.New("config: unknown key")
	// ErrInvalidValue marks a value that does not parse as its field's type,
	// a value of the wrong YAML shape, or two sources that conflict (a
	// secret set both directly and through its _FILE variable).
	// [ParseDuration] and [ParseByteSize] return it too.
	ErrInvalidValue = errors.New("config: invalid value")
	// ErrInlineSecret marks a [Secret] written as a literal in the YAML file
	// or given as a flag. Secrets in the file must be references
	// (file:<path> or env:<NAME>).
	ErrInlineSecret = errors.New("config: secret written inline")
	// ErrSecretUnavailable marks a secret reference that cannot be resolved:
	// the file is missing, unreadable or empty, or the variable is unset or
	// empty.
	ErrSecretUnavailable = errors.New("config: secret unavailable")
	// ErrSyntax marks a YAML file or .env file that does not parse, or a YAML
	// file with more than one document.
	ErrSyntax = errors.New("config: syntax error")
	// ErrTooLarge marks a configuration, .env or secret file larger than
	// [Options.MaxFileSize].
	ErrTooLarge = errors.New("config: file too large")
	// ErrSchema marks a configuration type Load, [Fields], [ExampleYAML],
	// [EnvDocs] or [RegisterFlags] cannot use: not a struct, an unsupported
	// tag combination, an invalid default, or two keys that map to the same
	// environment variable. It is a programmer error and is returned
	// directly, not inside an [*Error].
	ErrSchema = errors.New("config: invalid configuration type")

	errNoPrefix    = errors.New("config: an environment prefix is required")
	errFlagDefined = errors.New("config: flag already defined")
)

// Problem is one thing wrong with the configuration: where the value came
// from, the dotted key it belongs to, and what is wrong. Problem implements
// error, so a Validate method (see [Load]) can return one, or several joined
// with [errors.Join]; Load fills in the Source of a Problem that names a Key
// but no Source.
//
// Msg never contains the value of a [Secret].
//
//nolint:errname // an entry of Error.Problems; "ProblemError" would misname it
type Problem struct {
	// Source is where the offending value came from; zero when the problem
	// is not tied to one source.
	Source Source
	// Key is the dotted configuration key, for example "http.addr"; empty
	// when the problem concerns a whole file.
	Key string
	// Msg says what is wrong, for example "unknown key".
	Msg string
	// Err is the sentinel or underlying error, returned by Unwrap. It may be
	// nil for problems a Validate method creates.
	Err error
}

// Error returns the problem as "source: key: message", leaving out empty
// parts.
func (p Problem) Error() string {
	parts := make([]string, 0, 3)
	if s := p.Source.String(); s != "" {
		parts = append(parts, s)
	}
	if p.Key != "" {
		parts = append(parts, p.Key)
	}
	msg := p.Msg
	if msg == "" && p.Err != nil {
		msg = p.Err.Error()
	}
	return strings.Join(append(parts, msg), ": ")
}

// Unwrap returns p.Err.
func (p Problem) Unwrap() error { return p.Err }

// Error is the error Load returns when the configuration is wrong. It holds
// every problem found, not just the first, in the order they were found:
// file, environment, flags, secret references, then validation.
type Error struct {
	// Problems lists what is wrong. It is never empty.
	Problems []Problem
	// UnknownEnv names (never values) the variables with the configured
	// prefix that no key uses, as in [Loaded.UnknownEnv]: a likely typo is
	// often the reason a value is missing.
	UnknownEnv []string
}

// Error returns a one-line message for one problem, or a header line and one
// indented line per problem.
func (e *Error) Error() string {
	if len(e.Problems) == 1 {
		return "config: " + e.Problems[0].Error()
	}
	var b strings.Builder
	b.WriteString("config: ")
	b.WriteString(strconv.Itoa(len(e.Problems)))
	b.WriteString(" problems:")
	for i := range e.Problems {
		b.WriteString("\n  - ")
		b.WriteString(e.Problems[i].Error())
	}
	return b.String()
}

// Unwrap returns the problems, so [errors.Is] and [errors.As] look into each.
func (e *Error) Unwrap() []error {
	out := make([]error, len(e.Problems))
	for i := range e.Problems {
		out[i] = e.Problems[i]
	}
	return out
}

// problemError is an error with its own message that matches a sentinel
// (kind) with errors.Is and unwraps to an optional cause.
type problemError struct {
	msg   string
	kind  error
	cause error
}

// Error returns the message.
func (e *problemError) Error() string { return e.msg }

// Is reports whether target is the sentinel e matches.
func (e *problemError) Is(target error) bool { return target == e.kind }

// Unwrap returns the cause.
func (e *problemError) Unwrap() error { return e.cause }

// newError returns an error with the formatted message that matches kind.
func newError(kind, cause error, format string, args ...any) error {
	return &problemError{msg: fmt.Sprintf(format, args...), kind: kind, cause: cause}
}

// invalidf returns an ErrInvalidValue error with the formatted message.
func invalidf(format string, args ...any) error {
	return newError(ErrInvalidValue, nil, format, args...)
}

// quote quotes a value for an error message, shortening long values.
func quote(s string) string {
	const limit = 64
	if r := []rune(s); len(r) > limit {
		s = string(r[:limit]) + "..."
	}
	return strconv.Quote(s)
}
