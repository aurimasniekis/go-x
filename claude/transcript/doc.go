// Package transcript finds and reads the session transcripts Claude Code
// writes, and derives token usage and usage-limit state from them.
//
// A transcript is a JSON Lines file,
// <config dir>/projects/<project key>/<session id>.jsonl, that Claude Code
// appends to while a session runs, interactive or print mode. The format
// is not documented by Claude Code: this package decodes an allowlisted
// subset of each record, ignores everything else, and was last checked
// against [TestedVersion]. The whole API is experimental for that reason.
//
// The main entry points are:
//
//   - [Find] locates a session's file in a config directory.
//   - [NewScanner] reads records from a byte offset, incrementally, with
//     caps on line length and bytes per scan. [Scanner.Offset] is the
//     position to resume from on the next scan.
//   - [SumUsage] folds records into per-model token counts and Claude's
//     own cost estimate.
//   - [LimitTracker] follows usage-limit records: set, wrap-up and cleared.
//
// The scanner reads from an [io.ReaderAt], so transcripts on other
// machines can be scanned by adapting any remote file read to that
// interface; the package itself touches only the [io/fs] and [io]
// interfaces it is given.
//
// # Concurrency
//
// A [Scanner] and a [LimitTracker] are not safe for concurrent use. The
// zero value of a [LimitTracker] is ready to use. [Usage] and [Record]
// values are plain data. Find and SumUsage are safe for concurrent use.
package transcript
