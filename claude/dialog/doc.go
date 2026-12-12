// Package dialog recognizes Claude Code's interactive dialogs in terminal
// screen text: whether the program waits at a dialog, which one, and,
// for a known dialog whose answer is safe and that the caller opted in
// to, the keys that answer it.
//
// It is pure: it reads a screen as herdr-core's terminal.read returns it
// (see the herdr/core module) and returns data. It never reads a
// terminal, types or waits; the caller decides when to look and whether
// to send the keys.
//
// # Classify only by default
//
// [Classify] and the zero [Classifier] only classify: Result.Kind says
// [None], [Known] or [Unknown], and Result.Keys is always empty. To
// answer, opt in per entry with Classifier.Answer:
//
//	cl := dialog.Classifier{Answer: []string{dialog.IDThemePicker}}
//	r := cl.Classify(screen.Text, dialog.Context{Version: "2.1.336"})
//	if len(r.Keys) > 0 {
//		_, err = client.Keys(ctx, terminal, r.Keys...)
//	}
//
// # How a screen is read
//
//  1. [Find] looks for a dialog at the bottom of the screen: an option
//     line with the selection cursor and a confirm footer, numbered
//     options, or (weak) a block of options. Dialog text higher up, in a
//     transcript, is not a dialog, and neither is the input prompt.
//  2. [Never] checks the dialog's lines against the never-answer list:
//     permission and tool prompts, login, credentials and the trust of
//     MCP servers or hooks. Such a dialog is [Unknown] and never
//     answered, unless an entry exempts exactly its own fixed lines
//     (Entry.NeverExempt).
//  3. The registry ([DefaultRegistry], or Classifier.Registry): the first
//     [Entry] whose version range, text and options match decides. Its
//     answer may decline for the [Context], such as a trust dialog for
//     a directory the caller did not provision; the dialog is then
//     [Unknown].
//  4. Anything else that looks like a dialog is [Unknown]: reported,
//     never guessed.
//
// The default registry covers the dialogs Claude Code shows at start or
// in an unattended session that have an answer granting nothing new:
// the theme picker, directory trust for --add-dir, the Code Mode opt-in,
// auto mode's onboarding question, the managed-settings approval and the
// LSP plugin recommendation. Configuration from claude/settings
// (settings.UnattendedState) prevents most of them up front; this
// package is the safety net. Claude Code changes its dialogs between
// releases, so a changed dialog stops matching and is reported as
// [Unknown]: screen texts were read from Claude Code 2.1.316 to 2.1.336.
//
// Experimental: the registry follows Claude Code's interface, and its
// entries and their IDs change when the interface does.
//
// # Concurrency and zero values
//
// Every function is safe for concurrent use. The zero [Classifier] uses
// [DefaultRegistry] and answers nothing; the zero [Context] knows no
// version, so entries with a version range (all default ones) do not
// match and their dialogs are [Unknown].
package dialog
