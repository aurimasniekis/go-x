// Package interactive runs full interactive Claude Code in herdr-core
// terminals and supervises it: the interactive twin of claude/headless, built
// on herdr/core (terminals), claude/settings (configuration and launch),
// claude/dialog (dialogs) and term/recording (recordings).
//
// # Entry points
//
// [New] wraps a *core.Client. [Client.Start] runs Claude Code from a [Spec]
// (usually the launch of a claude/settings profile); [Client.Adopt] and
// [Client.List] take over terminals that already run it. All three return a
// [Session].
//
// A Session follows the program's OSC 7501 status as a typed [State]
// ([Session.State], [Session.Events], [Session.Wait], and [Session.WaitTurn] for
// the turn after a [Session.Send]); types into it safely
// ([Session.Send] with a [Gate], [Session.Keys]); stops it ([Session.Interrupt],
// [Session.Stop]); reads its screen ([Session.Screen]) and watches it for
// dialogs ([Session.Watch]); and records and shows its terminal
// ([Session.Record], [Session.Observe], [Session.Takeover],
// [Session.HoldSize]).
//
// # Secrets
//
// herdr-core keeps a terminal's environment in plain text, so
// settings.Launch.SecretEnv never goes into the run request. [Client.Start]
// writes it to a private file on the host and starts Claude Code through a
// [Shim] that reads and deletes the file first: [ShimPOSIX] (the default, a
// /bin/sh command) or [ShimSelf] (the host application's own binary, which
// calls [LaunchShim]). [WithSecretsDir] picks where the file lives and
// [Client.SweepSecrets] removes ones a crash left behind.
//
// # Input gating
//
// [GateIdle], the default, types only when Claude Code takes a new message;
// [GateQueued] also types during a turn, where Claude Code queues the message;
// [GateNone] types anyway. A refused message is a *[GateError].
//
// # Dialogs
//
// [Session.Watch] classifies the screen with claude/dialog. It reports
// dialogs, and answers one only when [WatchAutoAnswer] names its entry.
//
// # Recording
//
// [Session.Record] writes the output to a term/recording Writer with the
// recording's own sequence numbers, size and gap records, and optionally
// fans the records out through a recording.Hub ([RecordTo]) for live viewers.
// Transports for those viewers stay in the application.
//
// # Concurrency and zero values
//
// A Client and a Session are safe for concurrent use: a Session keeps no
// state besides the terminal's address, and asks the core each time. There is
// no usable zero Client; use [New]. Nothing is logged without [WithLogger].
// Operations that need terminal.attach or events.subscribe return
// core.ErrUnsupported on a core without them, except [Session.Events], which
// polls.
package interactive
