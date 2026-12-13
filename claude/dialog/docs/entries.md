---
title: Custom entries
weight: 30
summary: "Recognize and answer dialogs the default registry does not know: writing an Entry, version ranges, exact options, NeverExempt and fixture tests."
---

A `Classifier` takes its own registry. Start from `DefaultRegistry` (a
new slice each call) and append, or build a registry from scratch.

```go
notNow := dialog.Entry{
    ID:         "something_new",
    MinVersion: "2.1.340",
    Text:       []string{"Something new (preview)"},
    Options:    []string{"Turn it on", "Not now"},
    Answer: func(d dialog.Dialog, _ dialog.Context) (dialog.Answer, bool) {
        keys, ok := d.Select("Not now")
        return dialog.Answer{Choice: "not_now", Keys: keys}, ok
    },
}
cl := dialog.Classifier{
    Registry: append(dialog.DefaultRegistry(), notNow),
    Answer:   []string{"something_new"},
}
```

Entries are tried in order and the first match decides, so put a narrow
entry before a broad one.

## Matching

An entry matches a dialog when all of these hold:

- the `Context.Version` is within `MinVersion` and `MaxVersion` (either
  may be empty; with both empty the version is not checked);
- every phrase in `Text` appears on the dialog's lines, compared with
  white space collapsed, so a sentence wrapped over two lines matches;
- with `Options` set, the dialog's options are exactly those, in any
  order. Options are compared without the cursor, the number and the
  current-value check mark; other marks stay (the auto mode question's
  default option reads `Yes ✔`).

Prefer stable phrases (a title, a question) over body text, and always set
`Options`: a dialog that adds an option (such as "Yes, and always") is a
different dialog and should not be answered by the old rule.

## Answering

`Answer` returns the decision for one screen. Return `false` to decline:
the dialog is then `Unknown` with `answer_declined` and the entry's ID. A
nil `Answer` always declines, which is a way to name a dialog you only
want to recognize and report.

Helpers on `Dialog`:

- `Select(prefix)` returns the keys that move to an option and confirm it;
- `Between(after, before)` returns the text between two lines, joined
  (for a path that wraps);
- `Has(text)` checks for a phrase.

`Context.Provisioned` is the directory check `add_dir_trust` uses. Keep
`Choice` a fixed word, never screen text: it is meant to be logged.

## Dialogs on the never-answer list

A dialog whose own fixed text contains a word on the never-answer list
can be answered only through `NeverExempt`: patterns for whole lines of
the entry's text. The never-answer list is checked again without exactly
those lines, and any listed word elsewhere still blocks it. Anchor the
patterns to whole lines and keep variable parts tight, as
`managed_settings` does for its summary line. Entries for permission,
login or credential prompts do not belong in a registry at all.

## Testing an entry

Keep a fixture per dialog: the screen as `terminal.read` returns it, with
paths and names replaced by placeholders. Test that the entry answers the
fixture, declines what it must decline, and does not match a variant with
another option set or the same text quoted above the input box.
