package policy

import (
	"errors"
	"fmt"
	"strings"
)

// Errors returned by this package. Match them with errors.Is.
var (
	// ErrDenied is returned by Permit and PermitApproved for a decision that
	// does not allow the operation, the zero Decision included.
	ErrDenied = errors.New("policy: denied")
	// ErrApprovalRequired is returned by Permit for a decision that needs an
	// approval.
	ErrApprovalRequired = errors.New("policy: approval required")
	// ErrUnhandledObligation is returned by Permit and PermitApproved when a
	// decision carries an obligation type the caller did not name.
	ErrUnhandledObligation = errors.New("policy: unhandled obligation")
	// ErrInvalidInput is returned by Evaluate and Explain when the input does
	// not match the schema or the limits.
	ErrInvalidInput = errors.New("policy: invalid input")
	// ErrIndeterminate is returned by Evaluate and Explain when no decision
	// can be reached. It wraps an *EvalError or a *ConflictError.
	ErrIndeterminate = errors.New("policy: indeterminate")
	// ErrInvalidPolicy is returned by the parsers, Canonical, Digest and
	// Compile for a policy or set that cannot be used.
	ErrInvalidPolicy = errors.New("policy: invalid policy")
	// ErrInvalidSchema is returned by ParseSchema, SchemaOf and Compile.
	ErrInvalidSchema = errors.New("policy: invalid schema")
	// ErrInvalidOption is returned by New for a bad option, and by Compile for
	// a bad compile option.
	ErrInvalidOption = errors.New("policy: invalid option")
	// ErrVocabularyTooLarge is returned by Engine.Vocabulary when what it
	// would list is over its bound.
	ErrVocabularyTooLarge = errors.New("policy: vocabulary too large")
	// ErrMissingAttribute is wrapped by an *EvalError when an expression read
	// an attribute the input does not have.
	ErrMissingAttribute = errors.New("policy: missing attribute")
)

// detail is the text of one particular problem, wrapped by a sentinel or a
// *CompileError.
type detail string

func (d detail) Error() string { return string(d) }

func problem(format string, args ...any) error { return detail(fmt.Sprintf(format, args...)) }

// EvalError says which expression failed. Its text holds names and positions
// from the policy, never values from the input.
type EvalError struct {
	Layer, Policy, Rule string // Rule is "" for the default of a policy
	Field               string // "when", "compute.<name>" or "result"
	Line, Column        int    // position within the expression, 0 if unknown
	Attribute           string // the missing attribute, if that was the cause
	Reason              string // what went wrong
}

// Error implements the error interface.
func (e *EvalError) Error() string {
	s := fmt.Sprintf("layer %q, policy %q, rule %q, %s", e.Layer, e.Policy, e.Rule, e.Field)
	if e.Line > 0 {
		s += fmt.Sprintf(" at %d:%d", e.Line, e.Column)
	}
	return s + ": " + e.Reason
}

// Unwrap returns ErrMissingAttribute if an absent attribute was the cause.
func (e *EvalError) Unwrap() error {
	if e.Attribute != "" {
		return ErrMissingAttribute
	}
	return nil
}

// ConflictError says that two rules gave a Single obligation type different
// parameters.
type ConflictError struct {
	Type string // the obligation type
}

// Error implements the error interface.
func (e *ConflictError) Error() string {
	return fmt.Sprintf("conflicting %q obligations", e.Type)
}

// CompileError says which part of a set did not compile. It matches
// ErrInvalidPolicy. It is the first problem Compile found; [Problems] lists the
// others too.
type CompileError struct {
	Layer, Policy, Rule string // empty where not applicable
	Field               string // empty, or the part of the rule or policy
	Err                 error  // the cause

	info *compileInfo // set by Compile
}

// Error implements the error interface.
func (e *CompileError) Error() string {
	var s strings.Builder
	s.WriteString("policy: invalid policy")
	for _, p := range [...]struct{ name, value string }{{"layer", e.Layer}, {"policy", e.Policy}, {"rule", e.Rule}} {
		if p.value != "" {
			fmt.Fprintf(&s, ", %s %q", p.name, p.value)
		}
	}
	if e.Field != "" {
		s.WriteString(", " + e.Field)
	}
	s.WriteString(": " + e.Err.Error())
	return s.String()
}

// Unwrap returns ErrInvalidPolicy and the cause.
func (e *CompileError) Unwrap() []error { return []error{ErrInvalidPolicy, e.Err} }
