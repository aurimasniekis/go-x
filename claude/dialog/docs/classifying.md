---
title: Classifying a screen
weight: 10
summary: "Read a Claude Code session's screen with herdr-core, classify it, and act on None, Known and Unknown: when to look and what to report."
---

`claude/dialog` reads text. Getting the text and acting on the result is
the caller's job. This guide shows the usual loop around a Claude Code
session that runs in a herdr-core terminal.

## Get the screen

Read the visible screen, without history. A dialog is always the bottom
of the screen, and history above it only adds text that could look like a
dialog:

```go
s, err := client.Read(ctx, core.ReadRequest{Terminal: term})
if err != nil {
    return err
}
r := dialog.Classify(s.Text, c)
```

Any source of plain screen text works: a recorded screen, a test fixture
or a terminal emulator of your own. The text must be rendered (no escape
sequences), one line per screen row.

## Describe the session

The `Context` says what an answer may depend on. Fill it from the launch:

| Field | From |
| ----- | ---- |
| `Version` | `claude --version`; entries outside their version range do not match |
| `Dirs` | the working directory and every `--add-dir` you set up, as real absolute paths |
| `Home` | the home directory on the machine Claude Code runs on, to expand `~/` |
| `CodeMode` | whether the settings set `CLAUDE_CODE_EXPERIMENTAL_CODE_MODE` |
| `TrustedSettings` | the organization-managed settings you accept, as the dialog lists them |

Without a `Version`, no default entry matches: every dialog is `Unknown`
and the theme picker is `None`. That is deliberate: a dialog of a version
nobody checked is not assumed to be the same dialog.

## Act on the result

| `Kind` | Meaning | Usual action |
| ------ | ------- | ------------ |
| `None` | No dialog at the bottom of the screen | Nothing |
| `Known` | A registry dialog with an answer that is safe for the `Context` | Answer it if you opted in (`Keys`), or report it by `ID` |
| `Unknown` | A dialog that must not be answered | Report it to a person with `Lines` and `Signal` |

`Signal` says why: `screen_known` for a known dialog, `never_list` for a
permission, login or credential prompt, `screen_prompt` for a dialog no
entry knows, and `answer_declined` when an entry knows the dialog but its
answer is not safe here (`ID` then names the entry). `Choice` is a fixed
word of the entry (`yes`, `no`, `default`, `not_now`) and never screen
text, so it is safe to log; `Lines` is screen text.

## When to look

Classifying is cheap, but the screen changes while Claude Code draws.
A watcher that works well in practice:

- Look when the terminal has been quiet for a while (about ten seconds
  of no output), not on every output chunk: a half-drawn dialog may not
  match yet.
- Answer only before the session reports its first status. The default
  registry's dialogs are startup dialogs; once Claude Code reports a
  status through OSC 7501 (herdr-core's status words), a dialog on the
  screen came from the work itself, and the safe default is to report it.
- After sending keys, read the screen again. If the same dialog is still
  there, the answer failed: report it instead of sending the keys again.
- While a dialog is reported and unanswered, re-read with a growing delay;
  a person may answer it in the terminal.

## Unknown is not an error

`Unknown` is the expected result for anything new: Claude Code adds and
rewords dialogs between releases, and a reworded dialog stops matching on
purpose. Report it, and add an entry once its text is known (see
[Custom entries](entries.md)).
