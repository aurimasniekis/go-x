// Package humakit is glue for building APIs with huma v2 the go-x way: the
// same apperr errors, preconditions, pagination and replay rules in every
// service.
//
// # Errors
//
// [Problem] turns any error into a [*ProblemError], a huma StatusError that
// renders as an RFC 9457 problem+json document with a stable code, per-field
// errors and the Retry-After header. Codes and statuses come from
// [apperr.HTTPStatus] (reauth_required and mfa_required are 401, an If-Match
// mismatch is 412). [Install] makes huma's own errors (validation, unknown
// fields, body too large) use the same shape. Install changes huma's
// package-level NewError, which huma has no per-API hook for: call it once
// at start-up, before serving.
//
// [ProblemError.SetExtension] adds extension members such as a request ID to
// one problem, and [DocumentExtensions] declares them in the OpenAPI schema.
//
// # Preconditions
//
// [IfMatch] checks an If-Match header against the current version of a
// resource, [ETag] makes a strong entity tag from any JSON value, and
// [IfMatchInput] is the header as an embeddable huma input.
//
// # Pagination
//
// [EncodeCursor] and [DecodeCursor] make and read opaque cursors, [PageParams]
// is the cursor and limit input and [Paginate] builds a [Page] from one page
// of rows fetched with a limit of one more than requested.
//
// # Idempotency
//
// [Idempotent] runs a function at most once per Idempotency-Key and replays
// the stored result for a repeated request. [Idempotency] holds the
// [IdempotencyStore]; [MemoryIdempotencyStore] is an in-memory one.
//
// # Operation rules
//
// [RequireRules] adds a middleware that looks up the rule of each operation
// by its operation ID and refuses operations that have none; [MissingRules]
// finds them at start-up. [NewSchemaNamer] gives OpenAPI schemas
// package-prefixed names so equal type names never collide.
//
// # Concurrency
//
// Every function except [Install] and [DocumentExtensions], which are for
// start-up, is safe for concurrent use. [Idempotency] and
// [MemoryIdempotencyStore] are safe for concurrent use and must not be copied
// after first use.
package humakit
