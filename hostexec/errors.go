package hostexec

import (
	"context"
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

// TransportError reports that the ssh or container engine client failed:
// it could not be started, could not reach the target, or ended
// abnormally. The program may not have run at all, or may have been cut
// off part way.
//
// A connection that breaks while the program runs is usually not a
// TransportError: ssh then exits with 255, which reaches the caller as
// an [*ExitError] with Code 255 (see [Cmd.Wait]).
type TransportError struct {
	// Host is the target, as [Host.String] returns it. A failure in
	// [StartContainer], before the container exists, names the engine
	// and the container name if one was given: "docker:web" or "docker",
	// plus "@" and the engine's Host when that is another Host.
	Host string

	// Op is what was being done:
	//
	//   - "connect": starting the shared SSH connection, in
	//     [Host.Connect] or on first use. Nothing ran.
	//   - "start": starting the client, or the program through it, in
	//     [Cmd.Start] and the methods that call it, and in
	//     [StartContainer]. The program did not start.
	//   - "wait": the client ended abnormally (killed by a signal, or
	//     not waitable) after the program had started. The program may
	//     still be running on the target.
	//   - "signal": [Cmd.Signal], or the delivery of [Cmd.CancelSignal],
	//     could not reach the target.
	//   - "dial": ssh -W in [Host.DialUnix] failed, or reported a failure
	//     when the [Conn] was closed.
	//   - "close": [Host.Close] could not stop the shared SSH connection,
	//     or could not run the engine client to remove a container from
	//     [StartContainer].
	Op string

	// Stderr is what the client printed before the program started (at
	// most 64 KiB, from the end), useful for diagnosis. It is empty when
	// the client could not be started at all.
	Stderr string

	// Err is the cause: [ErrAuth] or [ErrHostKey] when the client's
	// message was recognized; otherwise the client's own [*ExitError]
	// (its exit status, not the program's), its start error, or the
	// error of the command that failed.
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

// Unwrap returns Err, but never exposes the client's own [*ExitError]:
// that is the exit status of ssh or the engine client, not of the
// program, so an [*ExitError] that [errors.As] finds is always the
// program's. When Err holds the client's [*ExitError], Unwrap returns only
// the context's error that Err also wraps ([context.Canceled] or
// [context.DeadlineExceeded]), or nil. Read the client's status from Err
// directly if you need it.
func (e *TransportError) Unwrap() error {
	if _, ok := errors.AsType[*ExitError](e.Err); !ok {
		return e.Err
	}
	for _, ctxErr := range []error{context.Canceled, context.DeadlineExceeded} {
		if errors.Is(e.Err, ctxErr) {
			return ctxErr
		}
	}
	return nil
}

// toolError is a failure that a tool on the target described on its
// standard error, classified as err.
type toolError struct {
	msg string
	err error
}

func (e *toolError) Error() string { return e.msg }
func (e *toolError) Unwrap() error { return e.err }

// lastLines returns the last n non-empty lines of s, trimmed and joined
// with "; ". Tools print the cause first and a summary last, so one line
// is not enough.
func lastLines(s string, n int) string {
	var lines []string
	for l := range strings.Lines(s) {
		if l = strings.TrimSpace(l); l != "" {
			lines = append(lines, l)
		}
	}
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "; ")
}

// lastLine returns the last non-empty line of s, trimmed.
func lastLine(s string) string {
	s = strings.TrimSpace(s)
	if i := strings.LastIndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	return strings.TrimSpace(s)
}
