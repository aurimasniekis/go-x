// Package apperr provides a transport-neutral application error: a stable
// machine-readable [Code], a message that is safe to show to clients,
// per-field problems and a wrapped cause that is never shown. HTTP, CLI and
// MCP layers classify every error with the same [CodeOf] and map it the same
// way.
//
// # Errors
//
// [New] and [Wrap] build an [*Error]. The code says what kind of failure it
// is ([CodeNotFound], [CodeConflict], [CodeInvalid], ...); applications may
// define their own codes as further [Code] constants. The Message is the
// text clients see, so it must never contain secrets, SQL or internal
// details; the wrapped cause (Err) is for logs only.
//
// [CodeOf] classifies any error: the code of the outermost [*Error] in the
// chain that has one, [CodeCanceled] and [CodeDeadlineExceeded] for context
// errors, and [CodeInternal] for everything else. A nil error has no code.
//
// [Error.Is] matches errors by code, so errors.Is(err, [ErrNotFound]) works
// with the sentinel [Err…] variables, one per built-in code.
//
// [Validation] collects field problems and turns them into one
// [CodeInvalid] error listing every field.
//
// # HTTP
//
// [HTTPStatus] maps a code to an HTTP status and [CodeForStatus] goes the
// other way. [ProblemWriter] turns any error into an RFC 9457
// problem+json document ([Problem]) and writes it; for unclassified errors
// it sends a generic message and logs the cause. [WriteProblem] is the
// zero-configuration shortcut. [Problem.Envelope] offers the alternative
// {"error":{"code":...,"message":...}} body, and [Problem.Err] turns a
// problem a client received back into an [*Error].
//
// # Zero values and concurrency
//
// The zero [Error] has no code, which [CodeOf] treats as unclassified. The
// zero [Validation] is empty and ready to use; it is not safe for
// concurrent use. The zero [ProblemWriter] writes about:blank problems with
// the default status mapping and logs nothing; a ProblemWriter is safe for
// concurrent use as long as its fields are not changed. An [*Error] or
// [*Problem] that is shared between goroutines must not be modified.
package apperr
