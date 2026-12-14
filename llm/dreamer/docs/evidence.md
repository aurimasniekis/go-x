---
title: Evidence
weight: 20
summary: "Transcripts, logs and custom sources; IDs, cursors, budgets and secret masking."
---

Evidence is what a dream learns from. Each item has an ID, a kind, an
optional time and text. The dreamer prefixes each ID with its source's
name, so `chat:s1.jsonl@0` is unique within a dream. Ops cite evidence by
that ID, and only by IDs the dream was given.

## Built-in sources

| Source | Reads | Item | Cursor |
| ------ | ----- | ---- | ------ |
| `TranscriptSource(name, fsys, files)` | Claude Code session transcripts (claude/transcript) | one user or assistant message's text, cut to `WithMessageBytes` (4 KiB) | byte offset per file |
| `TextSource(name, fsys, files)` | log or text files | a block of complete lines, up to `WithItemBytes` (4 KiB) | byte offset per file |
| `StaticSource(name, items...)` | fixed items: messages, tickets, notes from the host | the item | number of items read |

Transcript sources keep only conversational text: thinking, tool calls and
results, images, API error records and meta records are skipped. Text
sources leave an unfinished last line for the next dream, and read a file
again from the start when it became shorter than its cursor (log
rotation).

`fsys` is any `fs.FS`, such as `os.DirFS(dir)`. Files that implement
`io.ReaderAt` (`*os.File` does) are read from the cursor without reading
what came before.

## Cursors and budgets

The dreamer stores one cursor per source in its state collection. A dream
reads sources in the order given, each up to what is left of
`Budget.MaxEvidenceBytes` (256 KiB by default). A source that gets nothing
keeps its cursor.

Cursors move only when the dream's proposal is stored. If the backend fails,
a source fails or the store refuses the proposal, the next dream sees the
same evidence again. They do not move either when the budget ran out
(`Proposal.BudgetExhausted`).

## Secrets

Before any backend sees evidence, its text and metadata go through the
dreamer's redactor (`WithRedactor`, default `redact.New()`), which masks
tokens, keys and registered secrets. Give the memory store the same
redactor (`memory.WithRedactor`) so both sides agree on what a secret is.

## Writing a source

```go
type Source interface {
    Name() string
    Next(ctx context.Context, cursor []byte, budget int64) (items []dreamer.Evidence, next []byte, err error)
}
```

`Next` returns the items after `cursor` (nil: from the start) whose texts
fit in `budget` bytes, and the cursor after them. An item larger than the
budget is cut to fit rather than skipped. The same cursor must give the
same items again. Run the conformance suite in your tests:

```go
func TestMySource(t *testing.T) {
    dreamertest.Run(t, func(t *testing.T) (dreamer.Source, dreamertest.Appender) {
        src := newMySource(t)
        return src, func(t *testing.T, text string) { src.add(text) }
    })
}
```
