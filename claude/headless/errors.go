package headless

import (
	"errors"
	"fmt"
	"strings"
)

var (
	// ErrNotFound reports that the claude executable could not be found
	// on the target, either before starting it or as exit status 127.
	// Run, Query, Start and Version return it, wrapped; an [*ExitError]
	// with Code 127 also matches it.
	ErrNotFound = errors.New("headless: claude executable not found")

	// ErrNoResult reports that a one-shot run ended without a result
	// message, for example because the process was killed. Run and Query
	// return it; Session.Ask returns it when the session ends mid-turn.
	ErrNoResult = errors.New("headless: stream ended without a result")

	// ErrUnsupportedFlag reports that the CLI rejected a command-line
	// flag ("unknown option" on standard error), usually because it is
	// older than the option needs. An [*ExitError] whose Stderr says so
	// matches it.
	ErrUnsupportedFlag = errors.New("headless: claude does not support a flag")

	// ErrResumeFailed reports that a resumed session did not continue the
	// requested conversation: the CLI said it found no such conversation,
	// or its init message reported a different session ID. Run, Query
	// and Session methods return it, wrapped or through an [*ExitError].
	ErrResumeFailed = errors.New("headless: resume failed")

	// ErrClosed reports use of a Session after its input was closed or
	// the session ended.
	ErrClosed = errors.New("headless: session is closed")

	// ErrInvalidOption reports a malformed or conflicting option, such as
	// WithSessionID with a value that is not a UUID or both
	// WithPermissionHandler and WithPermissionPromptTool. Run, Query,
	// Start and Client.Command return it, wrapped, before starting
	// anything.
	ErrInvalidOption = errors.New("headless: invalid option")

	// ErrInvalidVersion reports a string without a MAJOR.MINOR.PATCH
	// version. ParseVersion and Client.Version return it, wrapped.
	ErrInvalidVersion = errors.New("headless: invalid version")

	// ErrLineTooLong reports a line on the CLI's standard output longer
	// than the limit set with WithMaxLineSize. The session ends with it.
	ErrLineTooLong = errors.New("headless: line too long")

	// ErrSlowConsumer reports that more messages were waiting than
	// WithMessageBuffer allows, because nobody read them. The session ends
	// with it.
	ErrSlowConsumer = errors.New("headless: message buffer full")

	// ErrNoTarget is returned by Client.Command when WithConfigFS or
	// WithFiles has an empty target: the temporary directory it stands
	// for is only created when claude starts.
	ErrNoTarget = errors.New("headless: upload target is chosen at start")
)

// ExitError reports that the claude process exited unsuccessfully without
// an error result that explains why. Run, Query, Session.Wait and
// Session.Messages return it.
type ExitError struct {
	// Code is the exit status. A process killed by signal n reports 128+n
	// (143 for SIGTERM) locally and in containers; over SSH a death by
	// signal is 255.
	Code int

	// Signal names the signal that killed the process, such as "TERM",
	// when it is known (local processes only).
	Signal string

	// Stderr is the end of the process's standard error, at most 8 KiB.
	Stderr string
}

// Error returns the exit status, the signal when known and the last line
// of Stderr.
func (e *ExitError) Error() string {
	var b strings.Builder
	fmt.Fprintf(&b, "headless: claude exited with status %d", e.Code)
	if e.Signal != "" {
		b.WriteString(" (signal " + e.Signal + ")")
	}
	if line := lastLine(e.Stderr); line != "" {
		b.WriteString(": " + line)
	}
	return b.String()
}

// Unwrap returns the sentinel that explains the exit, if one does:
// [ErrNotFound] for status 127, [ErrUnsupportedFlag] when standard error
// reports an unknown option, and [ErrResumeFailed] when it reports that
// the conversation to resume does not exist. Otherwise it returns nil.
func (e *ExitError) Unwrap() error {
	lower := strings.ToLower(e.Stderr)
	switch {
	case e.Code == 127:
		return ErrNotFound
	case strings.Contains(lower, "unknown option"):
		return ErrUnsupportedFlag
	case strings.Contains(lower, "no conversation found"):
		return ErrResumeFailed
	}
	return nil
}

// lastLine returns the last non-blank line of s, trimmed.
func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = strings.TrimSpace(s[i+1:])
	}
	return s
}

// DecodeError reports a line of standard output that looks like JSON but
// does not parse. Decode returns it; a session that reads such a line ends
// with it, because a message was lost.
type DecodeError struct {
	// Line is the offending line.
	Line []byte
	// Err is the JSON error.
	Err error
}

// Error describes the error and the start of the line.
func (e *DecodeError) Error() string {
	line := e.Line
	if len(line) > 80 {
		line = line[:80]
	}
	return fmt.Sprintf("headless: decode %q: %v", line, e.Err)
}

// Unwrap returns Err.
func (e *DecodeError) Unwrap() error { return e.Err }

// ControlError reports that the CLI answered a control request with an
// error, for example an unknown MCP server name in ToggleMCPServer. Every
// Session control method can return it.
type ControlError struct {
	// Subtype is the request's subtype, such as "set_model".
	Subtype string
	// Message is the CLI's error text.
	Message string
}

// Error returns the subtype and the CLI's message.
func (e *ControlError) Error() string {
	return "headless: control request " + e.Subtype + ": " + e.Message
}

// VersionError reports that the CLI is older than WithMinVersion
// requires. Run, Query and Start return it before starting a session.
type VersionError struct {
	// Have is the CLI's version, Need the required minimum.
	Have, Need Version
}

// Error names both versions.
func (e *VersionError) Error() string {
	return "headless: claude " + e.Have.String() + " is older than the required " + e.Need.String()
}
