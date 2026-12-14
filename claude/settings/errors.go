package settings

import (
	"errors"
)

var (
	// ErrInvalid reports a configuration that Claude Code would reject or
	// silently ignore. Every [*ValidationError] wraps it, so
	// errors.Is(err, ErrInvalid) is true for any validation failure.
	// NewTree returns it, wrapped, for a bad File, and Apply for a nil
	// Tree.
	ErrInvalid = errors.New("settings: invalid configuration")

	// ErrSyntax reports input that is not the expected JSON document.
	// ParseSettings, ParseMCPConfig, ParseState and UnmarshalJSON
	// methods return it, wrapped.
	ErrSyntax = errors.New("settings: malformed JSON")

	// ErrRuleSyntax reports a permission rule that is not "Tool" or
	// "Tool(specifier)", or that Claude Code skips where it appears.
	// ParsePermissionRule returns it; validation reports it in a
	// [*ValidationError].
	ErrRuleSyntax = errors.New("settings: malformed permission rule")

	// ErrUnknownHookEvent reports a hooks key that is not one of
	// [KnownHookEvents]. Validation reports it in a [*ValidationError].
	// To accept events newer than this package, render with
	// [AllowUnknown], or filter it out with [Problems] after Validate.
	ErrUnknownHookEvent = errors.New("settings: unknown hook event")

	// ErrUnknownKey reports a settings key that Claude Code does not
	// document. Validation reports it in a [*ValidationError]. To accept
	// keys newer than this package, render with [AllowUnknown], or filter
	// it out with [Problems] after Validate.
	ErrUnknownKey = errors.New("settings: unknown key")

	// ErrConflict reports two values that cannot both be set: an Extra
	// key that duplicates a typed field, a name used twice, flags that
	// exclude each other, or an environment variable that Auth or Render
	// sets.
	ErrConflict = errors.New("settings: conflicting values")

	// ErrPath reports a file path that is not a clean relative slash
	// path inside the tree, or a path that resolves outside the
	// directory being written. NewTree and Apply return it, wrapped;
	// validation reports it in a [*ValidationError].
	ErrPath = errors.New("settings: unsafe path")

	// ErrAuth reports an [Auth] with more than one credential.
	ErrAuth = errors.New("settings: more than one credential")

	// ErrGateway reports a profile with [Auth.GatewayOnly] that lacks the
	// gateway's address or token, carries another credential, or sets
	// settings, environment or state that would add one or reroute the
	// traffic. Profile.Render reports it in [*ValidationError] values.
	ErrGateway = errors.New("settings: gateway-only profile refuses other credentials")

	// ErrLayout reports a [Layout] whose directories are not absolute,
	// clean slash paths, or that lacks a directory the profile needs.
	// Profile.Render returns it, wrapped.
	ErrLayout = errors.New("settings: invalid layout")

	// ErrNotObject reports an existing file that Apply must merge into
	// but that does not hold a JSON object.
	ErrNotObject = errors.New("settings: file is not a JSON object")

	// ErrManifest reports an ownership manifest that Apply cannot read.
	// Pass [ResetCorrupt] to set it aside and start over.
	ErrManifest = errors.New("settings: corrupt manifest")
)

// ValidationError is one problem found by validation: where it is and
// what is wrong. Path names the value in the document, such as
// "hooks.PreToolUse[0].hooks[1].type", prefixed by the profile part
// ("user.settings.", "mcp.", ...) when Profile.Render reports it.
//
// It unwraps to Err and to [ErrInvalid]. Err wraps one of the package's
// sentinel errors, so callers can branch with errors.Is.
type ValidationError struct {
	// Path locates the invalid value. It is empty for problems with the
	// whole document.
	Path string

	// Err describes the problem and wraps a sentinel such as
	// [ErrRuleSyntax] or [ErrUnknownHookEvent].
	Err error
}

// Error returns the path and the problem.
func (e *ValidationError) Error() string {
	if e.Path == "" {
		return e.Err.Error()
	}
	return e.Path + ": " + e.Err.Error()
}

// Unwrap returns Err and [ErrInvalid].
func (e *ValidationError) Unwrap() []error {
	return []error{e.Err, ErrInvalid}
}

// Problems returns every [*ValidationError] in err's tree, in order. It
// looks through errors.Join and fmt.Errorf wrapping, but not inside a
// ValidationError. It returns nil for a nil err.
//
// Use it to inspect validation results or to ignore some classes of
// problems in a standalone Validate ([Profile.Render] takes
// [AllowUnknown] instead):
//
//	for _, p := range settings.Problems(err) {
//		if errors.Is(p, settings.ErrUnknownKey) {
//			continue // accept keys newer than this package
//		}
//		...
//	}
func Problems(err error) []*ValidationError {
	var out []*ValidationError
	var walk func(error)
	walk = func(e error) {
		switch x := e.(type) { //nolint:errorlint // walks the tree itself, one level at a time
		case nil:
		case *ValidationError:
			out = append(out, x)
		case interface{ Unwrap() []error }:
			for _, c := range x.Unwrap() {
				walk(c)
			}
		case interface{ Unwrap() error }:
			walk(x.Unwrap())
		}
	}
	walk(err)
	return out
}
