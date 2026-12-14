// Package logger builds the process-wide [log/slog] logger the same way in
// every service and carries correlation attributes through [context.Context].
//
// # Entry points
//
//   - [New] builds a [*slog.Logger] and its [*slog.LevelVar] from a [Config]
//     (level and format as plain strings, so they can come straight from flags
//     or environment variables) and [Option] values.
//   - [ParseLevel] parses a level name and returns [ErrInvalidLevel] for an
//     unknown one.
//   - [WithAttrs] stores attributes (a request ID, a job name) in a context;
//     every record logged with that context through a logger built by [New]
//     carries them at the top level, even below [slog.Logger.WithGroup].
//     [Attrs] reads them back.
//   - [ParseLevelLenient] and [WithLenientLevel] turn an unknown level into info.
//   - [WithService], [WithECS], [WithTraceIDs], [WithRedactor] and [WithReplaceAttr] add the
//     service identity, Elastic Common Schema key names, trace correlation
//     and attribute rewriting such as redaction. [WithErrorKey] renames the
//     [Err] attribute and [WithMaxCorrelationLen] caps correlation values.
//   - [Discard] is a logger that drops everything; [Err] makes the error attribute.
//
// The package writes only to the [io.Writer] it is given and keeps no global
// state. A nil writer discards output. Loggers and the level variable are safe
// for concurrent use, like the [log/slog] types they are built from; contexts
// are immutable, so [WithAttrs] never affects the parent context.
package logger
