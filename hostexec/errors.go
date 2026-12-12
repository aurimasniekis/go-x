package hostexec

import (
	"errors"
	"strconv"
	"strings"
)

var (
	// ErrNotFound reports that the program, or the file given to
	// [Host.LookPath], is not an executable in the target's PATH. Start,
	// Run, Output, CombinedOutput, DialCommand and LookPath return it,
	// wrapped.
	ErrNotFound = errors.New("hostexec: executable file not found")

	// ErrClosed reports that the Host has been closed. Every Host method
	// and every Start returns it, wrapped, after [Host.Close].
	ErrClosed = errors.New("hostexec: host is closed")

	// ErrAuth reports that ssh could not authenticate ("Permission
	// denied", "Too many authentication failures"). It is the Err of a
	// [*TransportError]. Recognizing it relies on ssh's English messages,
	// so it is best effort.
	ErrAuth = errors.New("hostexec: authentication failed")

	// ErrHostKey reports that ssh rejected the server's host key: it is
	// unknown under [HostKeyStrict], or it changed. It is the Err of a
	// [*TransportError], recognized from ssh's messages (best effort).
	ErrHostKey = errors.New("hostexec: host key verification failed")
)

// Internal errors for programming mistakes in the use of Cmd.
var (
	errNoHost         = errors.New("hostexec: Cmd was not created by Host.Command")
	errStarted        = errors.New("hostexec: already started")
	errNotStarted     = errors.New("hostexec: not started")
	errWaited         = errors.New("hostexec: Wait was already called")
	errPipeAfterStart = errors.New("hostexec: pipe requested after Start")
	errPipeTwice      = errors.New("hostexec: pipe requested twice or with the field already set")
	errOutputSet      = errors.New("hostexec: Stdout already set")
	errStderrSet      = errors.New("hostexec: Stderr already set")
)

// ExitError reports that the program ran and exited unsuccessfully.
// Wait, Run, Output and CombinedOutput return it; use [errors.As].
type ExitError struct {
	// Code is the exit status. A program killed by signal n reports
	// 128+n on the local machine and in containers. Over SSH, OpenSSH
	// reports death by signal as 255, the same code it uses for a lost
	// connection, so 255 is ambiguous there.
	Code int

	// Signal names the signal that killed the program, such as "TERM",
	// when that is known. Only the local backend can know it.
	Signal string

	// Stderr holds the end of the program's standard error (at most
	// 64 KiB) when [Cmd.Output] collected it; otherwise it is nil.
	Stderr []byte
}

// Error returns "exit status N", plus the signal when known.
func (e *ExitError) Error() string {
	msg := "hostexec: exit status " + strconv.Itoa(e.Code)
	if e.Signal != "" {
		msg += " (signal " + e.Signal + ")"
	}
	return msg
}

// TransportError reports that the ssh or container engine client failed
// before the program started, or that the connection broke. The program
// may not have run at all.
type TransportError struct {
	// Host is the target, as [Host.String] returns it. A failure in
	// [StartContainer], before the container exists, names the engine
	// and the container name if one was given: "docker:web" or "docker",
	// plus "@" and the engine's Host when that is another Host.
	Host string

	// Op is what was being done: "connect", "start", "signal" or "dial".
	Op string

	// Stderr is what the client printed before the program started (at
	// most 64 KiB, from the end), useful for diagnosis.
	Stderr string

	// Err is the cause: [ErrAuth] or [ErrHostKey] when the client's
	// message was recognized, otherwise the client's own [*ExitError] or
	// start error.
	Err error
}

// Error describes the failure, including the last line of Stderr.
func (e *TransportError) Error() string {
	var b strings.Builder
	b.WriteString("hostexec: ")
	b.WriteString(e.Host)
	b.WriteString(": ")
	b.WriteString(e.Op)
	if e.Err != nil {
		b.WriteString(": ")
		b.WriteString(e.Err.Error())
	}
	if line := lastLine(e.Stderr); line != "" {
		b.WriteString(": ")
		b.WriteString(line)
	}
	return b.String()
}

// Unwrap returns Err.
func (e *TransportError) Unwrap() error { return e.Err }

// toolError is a failure that a tool on the target described on its
// standard error, classified as err.
type toolError struct {
	msg string
	err error
}

func (e *toolError) Error() string { return e.msg }
func (e *toolError) Unwrap() error { return e.err }

// lastLine returns the last non-empty line of s, trimmed.
func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	return strings.TrimSpace(s)
}
