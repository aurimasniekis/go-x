package core

import (
	"encoding/json"
	"time"
)

// Info identifies a core: its permanent id and its display name.
type Info struct {
	// ID is the core's permanent random id, reset only when its state is
	// wiped.
	ID string `json:"id"`
	// Name is its display name, the hostname by default.
	Name string `json:"name"`
}

// HelloResult is the core's answer to hello.
type HelloResult struct {
	// Generation is the protocol generation the core speaks.
	Generation int `json:"generation"`
	// Version is the core's release, such as "0.1.23".
	Version string `json:"version"`
	// Core identifies the core.
	Core Info `json:"core"`
	// Framed reports that the connection switched to framed mode.
	Framed bool `json:"framed"`
	// Methods lists every method the core offers.
	Methods []string `json:"methods"`
	// Features lists the protocol features the core offers, such as
	// "attach", "size_control" and "put_chunks".
	Features []string `json:"features"`
	// LoginSession is the OS login the core inherited; nil when unknown.
	LoginSession *LoginSession `json:"login_session,omitempty"`
	// KeepsRunningAfterLogout is true when systemd lingering is enabled,
	// false when programs stop at the last logout, and nil when not
	// applicable or unknown.
	KeepsRunningAfterLogout *bool `json:"keeps_running_after_logout,omitempty"`
	// LogoutLingerUser is the account for an administrator's
	// "loginctl enable-linger"; empty when not applicable.
	LogoutLingerUser string `json:"logout_linger_user,omitempty"`
}

// LoginSession is the OS login session a core runs in.
type LoginSession struct {
	// ID is the session id.
	ID int `json:"id"`
	// User is the session's user id.
	User int `json:"user"`
	// GUI reports a graphical session; nil when unknown.
	GUI *bool `json:"gui,omitempty"`
}

// State is a terminal's lifecycle state. Unknown values pass through.
type State string

// Terminal states.
const (
	// StateLive is a terminal whose program runs, or a kept terminal
	// waiting for its new shell.
	StateLive State = "live"
	// StateFinished is a terminal whose program ended for good.
	StateFinished State = "finished"
)

// StatusState is the word a program reports through OSC 7501. Unknown
// values pass through.
type StatusState string

// Status words.
const (
	StatusIdle    StatusState = "idle"
	StatusWorking StatusState = "working"
	StatusDone    StatusState = "done"
	StatusBlocked StatusState = "blocked"
	StatusError   StatusState = "error"
	// StatusClear appears only in a [Report]: it removes a record (with
	// an ID, also its children).
	StatusClear StatusState = "clear"
)

// BlockedKind says what a blocked program waits for. Unknown values pass
// through.
type BlockedKind string

// Blocked kinds.
const (
	BlockedPermission BlockedKind = "permission"
	BlockedQuestion   BlockedKind = "question"
	BlockedAuth       BlockedKind = "auth"
)

// Reason says why a terminal's program ended, or why it is pending.
// Unknown values pass through.
type Reason string

// Reasons.
const (
	ReasonExited Reason = "exited"
	ReasonKilled Reason = "killed"
	// ReasonSignaled: a kept program died by signal without an exit code;
	// its terminal stays live and waits for a new shell.
	ReasonSignaled Reason = "signaled"
	// ReasonServerStop: the core was stopped.
	ReasonServerStop Reason = "server_stop"
	// ReasonHostShutdown: Windows is ending the session.
	ReasonHostShutdown Reason = "host_shutdown"
	// ReasonHolderLost: the process holding the terminal died.
	ReasonHolderLost Reason = "holder_lost"
	// ReasonStoppedByRestart: nothing ran it any more after a restart.
	ReasonStoppedByRestart Reason = "stopped_by_restart"
	// ReasonSpawnPending: the initial spawn timed out; the program may
	// still start.
	ReasonSpawnPending Reason = "spawn_pending"
)

// Terminal is one terminal as the core reports it, live or finished. Times
// are kept as the core sends them (milliseconds since the epoch), so a
// Terminal encodes back to exactly what was received; Created and Finished
// convert them.
type Terminal struct {
	// Address is "t7" on its own core, "machine/t7" for a terminal on a
	// machine that core added.
	Address string `json:"address"`
	// Name is the terminal's unique name among live terminals, if any.
	Name string `json:"name,omitempty"`
	// Argv is the program and its arguments.
	Argv []string `json:"argv"`
	// Cwd is the directory it started in.
	Cwd string `json:"cwd"`
	// State is StateLive or StateFinished.
	State State `json:"state"`
	// Labels are free-form key=value pairs, never interpreted by the core.
	Labels map[string]string `json:"labels"`
	// Parent is the terminal that started it, set once at start.
	Parent string `json:"parent,omitempty"`
	// Cols and Rows are the terminal's grid.
	Cols int `json:"cols"`
	Rows int `json:"rows"`
	// PID is the program's process id while it runs.
	PID *int `json:"pid,omitempty"`
	// CreatedMS is when the terminal was created, in ms since the epoch.
	CreatedMS int64 `json:"created_ms"`
	// FinishedMS is when its program ended, in ms since the epoch.
	FinishedMS *int64 `json:"finished_ms,omitempty"`
	// Reason says why its program ended or is pending.
	Reason Reason `json:"reason,omitempty"`
	// ExitCode is the program's exit code, when it exited with one.
	ExitCode *int `json:"exit_code,omitempty"`
	// Signal is the signal that ended the program, when one did.
	Signal *int `json:"signal,omitempty"`
	// Keep recovers a lost terminal in place with a new shell.
	Keep bool `json:"keep,omitempty"`
	// Remove removes it right after it exits (run's rm).
	Remove bool `json:"rm,omitempty"`
	// Notify reports that its parent gets notes about it.
	Notify bool `json:"notify,omitempty"`
	// DieWithParent is ignored by the core and always false.
	DieWithParent bool `json:"die_with_parent,omitempty"`
	// Status is the program's own OSC 7501 root record; nil if it never
	// reported, or after it exited.
	Status *Status `json:"status,omitempty"`
	// Records holds the program's other OSC 7501 records by id.
	Records map[string]Status `json:"records,omitempty"`
	// Reported says whether the program ever sent an OSC 7501 report.
	Reported bool `json:"reported,omitempty"`
	// StatusMS is when the status word last changed, in ms since the
	// epoch; nil if it never reported.
	StatusMS *int64 `json:"status_ms,omitempty"`
	// Turn goes up each time the status leaves working.
	Turn uint64 `json:"turn,omitempty"`
	// Title is the window title the program set.
	Title string `json:"title,omitempty"`
	// Foreground is what runs in it right now; nil once it has finished.
	Foreground *Foreground `json:"foreground,omitempty"`
	// FirstMessage is a template's first message that was not sent.
	FirstMessage *FirstMessage `json:"first_message,omitempty"`
	// Screen is "exact", or "inexact" after a core crash (older history
	// may be missing).
	Screen string `json:"screen"`
	// Identity is the terminal the program believes it runs in
	// (TERM_PROGRAM and version), fixed at start.
	Identity string `json:"identity,omitempty"`
	// Template is the template that started it.
	Template string `json:"template,omitempty"`
	// Submit, Stop and PasteGapMS are a template's overrides: the key that
	// submits a message, the stop key and the pause between paste and
	// submit.
	Submit     string `json:"submit,omitempty"`
	Stop       string `json:"stop,omitempty"`
	PasteGapMS *int64 `json:"paste_gap_ms,omitempty"`
}

// Live reports whether the terminal's state is StateLive.
func (t *Terminal) Live() bool { return t.State == StateLive }

// Created returns CreatedMS as a time.
func (t *Terminal) Created() time.Time { return time.UnixMilli(t.CreatedMS) }

// Finished returns FinishedMS as a time, and false when it is unset.
func (t *Terminal) Finished() (time.Time, bool) {
	if t.FinishedMS == nil {
		return time.Time{}, false
	}
	return time.UnixMilli(*t.FinishedMS), true
}

// Status is one OSC 7501 record, stored exactly as the program reported
// it.
type Status struct {
	// State is the program's word: idle, working, done, blocked or error.
	State StatusState `json:"state"`
	// Kind says what a blocked program waits for, when it said.
	Kind BlockedKind `json:"kind,omitempty"`
	// Progress is 0..100, when the program said.
	Progress *int `json:"progress,omitempty"`
	// App names the reporting program.
	App string `json:"app,omitempty"`
	// Title is a short title for what it does.
	Title string `json:"title,omitempty"`
	// Message is a longer message.
	Message string `json:"msg,omitempty"`
}

// Foreground is what runs in a terminal right now: its foreground process
// group's leader.
type Foreground struct {
	// PID is the leader's process id.
	PID int `json:"pid"`
	// Name is its name as the OS has it ("node", "vim", "sh").
	Name string `json:"name"`
	// Argv is its arguments.
	Argv []string `json:"argv"`
	// Cwd is its working directory.
	Cwd string `json:"cwd"`
}

// FirstMessage is a template's first message that was not sent, kept for
// inspection.
type FirstMessage struct {
	// Sent reports whether it went in.
	Sent bool `json:"sent"`
	// Reason says why it was not sent.
	Reason string `json:"reason,omitempty"`
	// Started reports whether the agent started working on it.
	Started *bool `json:"started,omitempty"`
	// Turn is the turn when it went in.
	Turn *uint64 `json:"turn,omitempty"`
}

// Size is a terminal grid in cells.
type Size struct {
	Cols int `json:"cols"`
	Rows int `json:"rows"`
}

// Display is what a viewer's own terminal looks like, used by the core to
// answer a program's display queries. Empty fields are left out.
type Display struct {
	// FG, BG and Cursor are colors as "#rrggbb".
	FG     string `json:"fg,omitempty"`
	BG     string `json:"bg,omitempty"`
	Cursor string `json:"cursor,omitempty"`
	// Cell is the cell size in pixels, [width, height]; nil leaves it out.
	Cell []int `json:"cell,omitempty"`
}

// RunResult is a started terminal, plus its output and how the wait ended
// when RunRequest.Wait was set.
type RunResult struct {
	Terminal

	// Output is the terminal's text when the wait ended, like Read.
	Output string `json:"output,omitempty"`
	// Wait is how the wait ended, with RunRequest.Wait.
	Wait *WaitResult `json:"wait,omitempty"`
}

// ListResult is the answer to List.
type ListResult struct {
	// Terminals are this machine's terminals followed by each connected
	// machine's ("machine/t7"), or the requested machine's.
	Terminals []Terminal `json:"terminals"`
	// HiddenFinished counts finished terminals left out (see
	// ListRequest.All).
	HiddenFinished int `json:"hidden_finished"`
	// Machines lists the machines added here and their lines.
	Machines []MachineView `json:"machines"`
}

// Screen is a terminal's text, from Read.
type Screen struct {
	// Text is the screen, plus the requested history.
	Text string `json:"text"`
	// Complete is false when part of what was asked for may be missing.
	Complete bool `json:"complete"`
	// How is "screen", "history" or "stitched" (a full-screen app, read
	// by scrolling it).
	How string `json:"how"`
	// Why says why it is incomplete: "working", "blocked" or "error" for
	// a full-screen app that was not scrolled, "gap" or "unaligned" for a
	// stitched read.
	Why string `json:"why,omitempty"`
}

// SendResult is the answer to Send.
type SendResult struct {
	// Status is the program's status word when the text went in; empty
	// when it never reported.
	Status StatusState `json:"status,omitempty"`
	// Turn is the turn when the text went in.
	Turn uint64 `json:"turn"`
	// Started reports whether it went working within a few seconds; nil
	// when it does not report status.
	Started *bool `json:"started,omitempty"`
	// Wait is how the turn ended, with SendRequest.Wait.
	Wait *WaitResult `json:"wait,omitempty"`
}

// WaitReason says how a wait ended. Unknown values pass through.
type WaitReason string

// Wait reasons.
const (
	WaitStatus     WaitReason = "status"
	WaitExit       WaitReason = "exit"
	WaitOutput     WaitReason = "output"
	WaitTimeout    WaitReason = "timeout"
	WaitNotStarted WaitReason = "not_started"
	WaitChildren   WaitReason = "children"
	WaitMessage    WaitReason = "message"
	// WaitRunning is a child that is still working.
	WaitRunning WaitReason = "running"
)

// WaitResult is how a wait ended. A wait that timed out is a check-in:
// Ended is false and the terminal still runs.
type WaitResult struct {
	// Terminal is the terminal waited on.
	Terminal string `json:"terminal"`
	// Ended is false on a timeout.
	Ended bool `json:"ended"`
	// Reason says how it ended.
	Reason WaitReason `json:"reason"`
	// Status is the program's exact word.
	Status StatusState `json:"status,omitempty"`
	// Turn is the terminal's turn counter.
	Turn uint64 `json:"turn"`
	// ExitCode and Signal are set when the program exited.
	ExitCode *int `json:"exit_code,omitempty"`
	Signal   *int `json:"signal,omitempty"`
	// Children holds one result per child, with WaitRequest.Children.
	Children []WaitResult `json:"children"`
	// From is the sender's address when a message ended the wait; empty
	// when a person sent it.
	From string `json:"from,omitempty"`
}

// KeysResult is the answer to Keys.
type KeysResult struct {
	// Status is the program's status word; empty when it never reported.
	Status StatusState `json:"status,omitempty"`
	// Turn is the terminal's turn counter.
	Turn uint64 `json:"turn"`
}

// InterruptOutcome says what an interrupt did. Unknown values pass through.
type InterruptOutcome string

// Interrupt outcomes.
const (
	// OutcomeStopped: it left working, or a shell got its prompt back.
	OutcomeStopped InterruptOutcome = "stopped"
	// OutcomeExited: the program exited.
	OutcomeExited InterruptOutcome = "exited"
	// OutcomeStillWorking: no change in time.
	OutcomeStillWorking InterruptOutcome = "still_working"
	// OutcomeUnknown: it does not report status.
	OutcomeUnknown InterruptOutcome = "unknown"
)

// InterruptResult is the answer to Interrupt.
type InterruptResult struct {
	// Outcome is what was observed.
	Outcome InterruptOutcome `json:"outcome"`
	// Key is the key sent: "esc" for programs that report status, else
	// "ctrl+c".
	Key string `json:"key"`
}

// PutResult is where a Put landed.
type PutResult struct {
	// Path is where the file landed, as the terminal's machine sees it.
	Path string `json:"path"`
	// Bytes is its size.
	Bytes int `json:"bytes"`
}

// FileReadResult is the answer to ReadFile.
type FileReadResult struct {
	// Text is the lines as they are in the file, line ends kept.
	Text string `json:"text"`
	// First and Last are the first and last line given, from 1; Last <
	// First means none.
	First int `json:"first"`
	Last  int `json:"last"`
	// Lines counts the lines in the file.
	Lines int `json:"lines"`
}

// FileResult is the answer to WriteFile and EditFile.
type FileResult struct {
	// Path is the file written.
	Path string `json:"path"`
	// Bytes is its new size.
	Bytes int `json:"bytes"`
}

// Edit replaces Old, which must occur exactly once in the file, with New.
type Edit struct {
	Old string `json:"old"`
	New string `json:"new"`
}

// Doc is an opaque JSON document and its version.
type Doc struct {
	// Value is the document; JSON null when it was never written or was
	// deleted.
	Value json.RawMessage `json:"value"`
	// Version is zero when it was never written. Deletions keep their
	// version.
	Version uint64 `json:"version"`
}

// MachineState is the state of a core's line to an added machine. Unknown
// values pass through.
type MachineState string

// Machine states.
const (
	MachineConnecting  MachineState = "connecting"
	MachineConnected   MachineState = "connected"
	MachineNeedsLogin  MachineState = "needs_login"
	MachineNeedsUpdate MachineState = "needs_update"
	MachineUnreachable MachineState = "unreachable"
	MachineBlocked     MachineState = "blocked"
	// MachineInboundOnly is a network device that may only connect in.
	MachineInboundOnly MachineState = "inbound_only"
)

// Machine is another machine a core added.
type Machine struct {
	// Name is what this core calls it: "rohan" in "rohan/t7".
	Name string `json:"name"`
	// Target is how it is reached: an ssh target, or (Via) a command.
	Target string `json:"target"`
	// Via reports that Target is a command that runs a shell line there,
	// given as its last argument.
	Via bool `json:"via,omitempty"`
	// ID is the other core's permanent id.
	ID string `json:"id"`
	// Host is what that core calls itself.
	Host string `json:"host"`
	// Session is the hc session there; empty for its default.
	Session string `json:"session,omitempty"`
	// Version is its hc version when last seen.
	Version string `json:"version"`
	// Temporary marks a short-lived machine, such as a sandbox.
	Temporary bool `json:"temporary,omitempty"`
	// KeepsRunningAfterLogout is the last observed systemd logout
	// protection; nil for old or unsupported cores.
	KeepsRunningAfterLogout *bool `json:"keeps_running_after_logout,omitempty"`
	// LogoutLingerUser is the remote account for loginctl enable-linger.
	LogoutLingerUser string `json:"logout_linger_user,omitempty"`
}

// MachineView is an added machine and the state of the line to it.
type MachineView struct {
	Machine

	// State is the line's state.
	State MachineState `json:"state"`
	// Why explains a state other than connected.
	Why string `json:"why,omitempty"`
	// SinceMS is since when it is not connected, in ms since the epoch.
	SinceMS *int64 `json:"since_ms,omitempty"`

	// Experimental: the fields below describe network devices and come
	// from herdr-core's unreleased network API; they may change.

	// Network reports a member of the device network.
	Network bool `json:"network,omitempty"`
	// Key is the member's public key (hex).
	Key string `json:"key,omitempty"`
	// Admin reports whether the member is an admin.
	Admin *bool `json:"admin,omitempty"`
	// Inbound and Outbound are its access scopes.
	Inbound  string `json:"inbound,omitempty"`
	Outbound string `json:"outbound,omitempty"`
	// ExpiresAt is the member's expiry, in Unix seconds.
	ExpiresAt *int64 `json:"expires_at,omitempty"`
	// ShadowsNetwork names a network member this SSH entry hides.
	ShadowsNetwork string `json:"shadows_network,omitempty"`
}

// ServerStatus is a core's identity, version, process and counts.
type ServerStatus struct {
	// Core identifies the core.
	Core Info `json:"core"`
	// Version is its release.
	Version string `json:"version"`
	// PID is its process id.
	PID int `json:"pid"`
	// UptimeMS is how long it has run, in milliseconds.
	UptimeMS int64 `json:"uptime_ms"`
	// Holder is the holder new terminals go to.
	Holder *HolderInfo `json:"holder,omitempty"`
	// Holders lists every holder; after an update older ones run their
	// terminals to the end.
	Holders []HolderInfo `json:"holders"`
	// Live and Finished count terminals.
	Live     int `json:"live"`
	Finished int `json:"finished"`
	// InstalledBy names the package manager hc came from, which updates
	// it; empty for a plain install.
	InstalledBy string `json:"installed_by,omitempty"`
	// KeepsRunningAfterLogout and LogoutLingerUser are as in HelloResult.
	KeepsRunningAfterLogout *bool  `json:"keeps_running_after_logout,omitempty"`
	LogoutLingerUser        string `json:"logout_linger_user,omitempty"`
}

// HolderInfo is one holder process, which keeps terminals' programs
// running across core restarts.
type HolderInfo struct {
	PID      int    `json:"pid"`
	Instance string `json:"instance"`
	// Current reports the same build as the core: it takes new
	// terminals; others drain.
	Current bool `json:"current"`
	// Terminals counts the live terminals it runs.
	Terminals int `json:"terminals"`
}

// TemplateInfo is a template the core can run by name.
type TemplateInfo struct {
	Name        string `json:"name"`
	Description string `json:"description"`
	// Command is the shell command that starts the agent.
	Command string `json:"command"`
	// Error is set when the file cannot be used.
	Error string `json:"error,omitempty"`
}

// Children selects which children of a terminal Wait waits on.
type Children string

// Children modes.
const (
	// ChildrenAll waits until none of the children is working.
	ChildrenAll Children = "all"
	// ChildrenAny returns the parent's unseen news (a turn ended, it
	// blocked, it hit an error, it exited), else waits for the next child
	// to stop working.
	ChildrenAny Children = "any"
)
