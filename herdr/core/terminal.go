package core

import (
	"context"
	"fmt"
	"maps"
	"time"
)

// RunRequest starts a program in a new terminal. Zero fields are left
// out, so the core's defaults apply.
type RunRequest struct {
	// Argv is the program and its arguments, or a template name and its
	// task: the template's command starts, and its body plus the rest of
	// Argv is sent as the first message once the agent is ready. With
	// neither Argv nor Line, the machine's own shell starts.
	Argv []string
	// Line is a shell line run by the machine's shell instead of Argv.
	Line string
	// Name is a unique name among live terminals: 1-32 of a-z 0-9 - _ .
	Name string
	// Cwd is the working directory; default the core's, or the home
	// directory with On.
	Cwd string
	// On runs it on another machine the core added; its address is then
	// "machine/t7".
	On string
	// Env overrides the core's environment. The core persists it in
	// plaintext in its state directory and shows it to anyone who can
	// connect: never pass secrets here; use SecretEnv.
	Env map[string]string
	// SecretEnv is environment for credentials, such as tokens. Run
	// stages it in a mode 0600 file in a private folder on the machine
	// the terminal runs on (through Exec, so the values travel as Exec
	// input, not as Run parameters), and starts the program through a
	// shell line that opens the file, deletes it, and only then loads
	// it and runs Argv (exec'd) or Line. The terminal's recorded line
	// (Terminal.Argv, RunResult.Argv) is therefore that wrapper line,
	// not your Argv; it names the file but holds no value. With
	// herdr-core 0.1.x the values are not in the core's state, in
	// listings, in events or in this package's logs; that is the core's
	// behavior, not this package's guarantee (a core that logs Exec
	// input at a debug level would keep them), and it is not verified
	// for On (the input then passes over the machine link). The file is
	// removed when Run fails or ctx ends; if the client dies between
	// staging and start it stays until the next SecretEnv run on that
	// machine sweeps it, after an hour.
	//
	// Names must be valid shell variable names, not also in Env, and not
	// ones that change the loading shell (PATH, IFS, ENV, SHELL, PS4 and
	// similar): those are ErrInvalid. Setting Argv and Line together is
	// an error. It needs a POSIX shell, mktemp and find on the machine,
	// and a program that prints its environment still shows it. A
	// template name in Argv does not work with it: the line replaces
	// Argv.
	SecretEnv map[string]string
	// Labels are free-form key=value pairs.
	Labels map[string]string
	// Parent is the parent terminal; NoParent starts it without one even
	// when the Client's caller is a terminal.
	Parent   string
	NoParent bool
	// NoNotify keeps the core from typing notes about it into its parent.
	NoNotify bool
	// OutliveParent keeps it running when its parent's program ends.
	OutliveParent bool
	// Remove removes it right after it exits.
	Remove bool
	// Keep recovers it in place with a new shell after it is lost.
	Keep bool
	// Wait waits until it is not working, like Wait, and returns its
	// output. Canceling ctx cancels the wait cooperatively; the program
	// keeps running.
	Wait bool
	// Timeout bounds the wait before it checks in; zero means the core's
	// wait_timeout (default 180s).
	Timeout time.Duration
	// Size is the initial grid; nil means the core's headless size
	// (default 200x120).
	Size *Size
	// Display is the caller's colors and cell size, answering the
	// program's display queries from its start; nil means defaults.
	Display *Display
}

// Run starts a program in a new terminal and returns it once it runs
// (terminal.run). With a template, the first message has been sent or
// not; see Terminal.FirstMessage.
//
// Errors: a *Error with KindInvalidParams, KindNameTaken,
// KindSpawnFailed, KindUnavailable, KindInvalidTemplate, KindNotFound,
// KindMachineUnknown, KindConfig or KindDenied; ErrUnsupported; ErrInvalid
// for a bad SecretEnv (it also returns the errors of Exec).
func (c *Client) Run(ctx context.Context, req RunRequest) (*RunResult, error) {
	p := runParams{
		Argv: req.Argv, Line: req.Line, Size: req.Size, Display: req.Display,
		Name: req.Name, Cwd: req.Cwd, On: req.On,
		Env: maps.Clone(req.Env), Labels: maps.Clone(req.Labels),
		Parent: req.Parent, NoParent: req.NoParent, NoNotify: req.NoNotify,
		OutliveParent: req.OutliveParent, Remove: req.Remove, Keep: req.Keep,
		Wait: req.Wait, Timeout: seconds(req.Timeout), Caller: c.caller,
	}
	if len(req.SecretEnv) > 0 {
		return c.runWithSecrets(ctx, req, p)
	}
	var r RunResult
	if err := c.do(ctx, "terminal.run", p, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// ListRequest selects terminals for List.
type ListRequest struct {
	// All includes finished terminals.
	All bool
	// Labels keeps only terminals carrying all of these labels.
	Labels map[string]string
	// On lists the terminals of one added machine only.
	//
	// Experimental: On is in herdr-core's unreleased schema (0.1.23).
	On string
}

// List returns the live terminals here and on connected machines, and
// the machines' lines (terminal.list). A machine that does not answer
// within a few seconds is left out, not waited on.
//
// Errors: a *Error with KindInvalidParams, KindMachineUnknown,
// KindUnavailable, KindNeedsUpdate or KindDenied; ErrUnsupported.
func (c *Client) List(ctx context.Context, req ListRequest) (*ListResult, error) {
	var r ListResult
	p := listParams{All: req.All, On: req.On, Labels: req.Labels}
	if err := c.do(ctx, "terminal.list", p, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// Get returns one terminal, live or finished (terminal.get). terminal is
// an address ("t7", "machine/t7") or a name.
//
// Errors: a *Error with KindNotFound, KindMachineUnknown or KindDenied;
// ErrUnsupported.
func (c *Client) Get(ctx context.Context, terminal string) (*Terminal, error) {
	return c.terminalCall(ctx, "terminal.get", terminalParams{Terminal: terminal, Caller: c.caller})
}

// Kill ends a terminal's program (hangup, then terminate, then kill) and
// returns the terminal as observed after (terminal.kill).
//
// Errors: a *Error with KindNotFound, KindMachineUnknown,
// KindUnavailable or KindDenied; ErrUnsupported.
func (c *Client) Kill(ctx context.Context, terminal string) (*Terminal, error) {
	return c.terminalCall(ctx, "terminal.kill", terminalParams{Terminal: terminal, Caller: c.caller})
}

// Remove removes a finished terminal (terminal.rm).
//
// Errors: a *Error with KindLive (kill it first), KindNotFound,
// KindMachineUnknown, KindUnavailable or KindDenied; ErrUnsupported.
func (c *Client) Remove(ctx context.Context, terminal string) error {
	return c.do(ctx, "terminal.rm", terminalParams{Terminal: terminal, Caller: c.caller}, &removeResult{})
}

// Keep sets whether a live terminal is recovered with a new shell after
// it is lost (terminal.keep). Streams end on loss; attach again after
// the restarted event. keep true turns recovery on, false turns it off.
// terminal.keep takes no caller in herdr-core's schema, so WithCaller
// does not apply.
//
// Errors: a *Error with KindNotFound, KindInvalidParams (not live),
// KindUnavailable or KindDenied; ErrUnsupported.
func (c *Client) Keep(ctx context.Context, terminal string, keep bool) (*Terminal, error) {
	return c.terminalCall(ctx, "terminal.keep", keepParams{Terminal: terminal, Keep: keep})
}

// Label sets labels on a terminal; an empty value removes that label
// (terminal.label).
//
// Errors: a *Error with KindNotFound, KindMachineUnknown,
// KindInvalidParams, KindUnavailable or KindDenied; ErrUnsupported.
func (c *Client) Label(ctx context.Context, terminal string, labels map[string]string) (*Terminal, error) {
	if labels == nil {
		labels = map[string]string{}
	}
	return c.terminalCall(ctx, "terminal.label", labelParams{Terminal: terminal, Labels: labels})
}

func (c *Client) terminalCall(ctx context.Context, method string, p any) (*Terminal, error) {
	var t Terminal
	if err := c.do(ctx, method, p, &t); err != nil {
		return nil, err
	}
	return &t, nil
}

// ReadRequest selects what Read returns.
type ReadRequest struct {
	// Terminal is an address or name.
	Terminal string
	// Lines is how many lines of history above the screen to include.
	Lines int
}

// Read returns a terminal's screen plus Lines of history as text, live
// or finished (terminal.read). A full-screen app is read by scrolling it
// ("stitched").
//
// Errors: a *Error with KindNotFound, KindMachineUnknown or KindDenied;
// ErrUnsupported.
func (c *Client) Read(ctx context.Context, req ReadRequest) (*Screen, error) {
	var s Screen
	p := readParams{Terminal: req.Terminal, Lines: req.Lines, Caller: c.caller}
	if err := c.do(ctx, "terminal.read", p, &s); err != nil {
		return nil, err
	}
	return &s, nil
}

// SendRequest is a message for a terminal's program.
type SendRequest struct {
	// Terminal is an address or name.
	Terminal string
	// Text is pasted, then submitted with Enter.
	Text string
	// Force types even if the program is blocked (it may answer its
	// dialog).
	Force bool
	// If types only when the status is exactly this: StatusIdle or
	// StatusWorking. Empty means any.
	If StatusState
	// Wait then waits for the turn this send started.
	Wait bool
	// Timeout bounds Wait before it checks in; zero means the core's
	// default.
	Timeout time.Duration
}

// Send pastes text into a terminal and presses Enter once a person's
// unfinished draft is sent or cleared (at most 60s after their last key),
// otherwise after about 3s of quiet (terminal.send). Canceling ctx
// cancels the send cooperatively: text already being typed is finished.
//
// Errors: a *Error with KindBlocked (use Force), KindStatusMismatch (If
// did not match), KindNotFound, KindMachineUnknown, KindFinished,
// KindUnavailable, KindInvalidParams, KindConfig, KindCancelled or
// KindDenied; ErrUnsupported.
func (c *Client) Send(ctx context.Context, req SendRequest) (*SendResult, error) {
	var r SendResult
	p := sendParams{
		Terminal: req.Terminal, Text: req.Text, Force: req.Force, If: req.If,
		Wait: req.Wait, Timeout: seconds(req.Timeout), Caller: c.caller,
	}
	if err := c.do(ctx, "terminal.send", p, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// WaitRequest says what Wait waits for.
type WaitRequest struct {
	// Terminal is an address or name; with Children, whose children
	// (default: the Client's caller).
	Terminal string
	// Children waits on children: ChildrenAll or ChildrenAny.
	Children Children
	// Output, for programs that do not report status, ends the wait when
	// output printed after it started contains this text.
	Output string
	// Timeout is when the wait checks in; zero means the core's
	// wait_timeout (default 180s).
	Timeout time.Duration
}

// Wait waits until a terminal's program is not working: any status word
// but working, or it exited or was lost (terminal.wait). It is a check-in:
// on timeout it returns with Ended false and the current status, not an
// error. A message to the caller also ends it (WaitMessage). Canceling
// ctx aborts the wait.
//
// Errors: a *Error with KindNotFound, KindMachineUnknown,
// KindInvalidParams, KindNeedsTarget, KindConfig, KindUnavailable or
// KindDenied; ErrUnsupported.
func (c *Client) Wait(ctx context.Context, req WaitRequest) (*WaitResult, error) {
	var r WaitResult
	p := waitParams{
		Terminal: req.Terminal, Children: req.Children, Output: req.Output,
		Timeout: seconds(req.Timeout), Caller: c.caller,
	}
	if err := c.do(ctx, "terminal.wait", p, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// Keys presses named keys ("enter", "esc", "tab", "up", "ctrl+c",
// "alt+x", "f5", "a", ...) after about 3s of quiet, encoded for the
// program's keyboard modes (terminal.keys).
//
// Errors: a *Error with KindNotFound, KindMachineUnknown, KindFinished,
// KindUnavailable, KindInvalidParams or KindDenied; ErrUnsupported, and
// ErrInvalid when keys is empty.
func (c *Client) Keys(ctx context.Context, terminal string, keys ...string) (*KeysResult, error) {
	if len(keys) == 0 {
		return nil, fmt.Errorf("core: terminal.keys: %w: no keys", ErrInvalid)
	}
	var r KeysResult
	p := keysParams{Terminal: terminal, Keys: keys, Caller: c.caller}
	if err := c.do(ctx, "terminal.keys", p, &r); err != nil {
		return nil, err
	}
	return &r, nil
}

// Interrupt presses the stop key (esc if the program reports status,
// else ctrl+c) and reports what it observed within timeout; zero means
// the core's default (10s). It never escalates (terminal.interrupt).
// terminal.interrupt takes no caller in herdr-core's schema, so
// WithCaller does not apply.
//
// Errors: a *Error with KindNotFound, KindMachineUnknown, KindFinished,
// KindUnavailable, KindInvalidParams or KindDenied; ErrUnsupported.
func (c *Client) Interrupt(ctx context.Context, terminal string, timeout time.Duration) (*InterruptResult, error) {
	var r InterruptResult
	p := interruptParams{Terminal: terminal, Timeout: seconds(timeout)}
	if err := c.do(ctx, "terminal.interrupt", p, &r); err != nil {
		return nil, err
	}
	return &r, nil
}
