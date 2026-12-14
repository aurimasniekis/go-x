---
title: Rendering and splitting
weight: 10
summary: "What each Markdown construct becomes, how a body is split into messages, and how to hook code blocks."
---

> **Deprecated:** this module moved to `github.com/aurimasniekis/go-x/telegram/markdown`;
> it gets no further updates. Use `telegram/markdown`, which has the same API.

`Parse` reads a body once; `Document.Render` can be called many times
with different options (for example a message and a caption).

## What becomes what

| Markdown | Telegram |
| -------- | -------- |
| `**bold**`, `*italic*`, `~~strike~~` | `bold`, `italic`, `strikethrough` |
| heading | bold line |
| inline code | `code` (plain text inside a link) |
| fenced or indented code | `pre` with the language, when it is a plain name |
| block quote | `blockquote`, `expandable_blockquote` from 400 units or 6 lines |
| list, task list | lines with bullets, numbers and ☐ / ☑ |
| table | monospace `pre` when at most `Options.TableWidth` (60) wide, else "[table too wide]" |
| footnotes | "[n]" marks and a list after a rule |
| raw HTML | its text; `<br>` is a line break; `<details>` becomes a bold summary and an expandable quote |
| image | image mark and alt text, a link when `Options.Links` accepts the URL |

Telegram's nesting rules are kept: `pre` and `code` contain nothing and sit in no
style, links contain no code, and quotes do not nest. Where the Markdown
nests otherwise, the outer entities are closed around the inner one and
reopened after it.

## Offsets are UTF-16

Offsets and lengths count UTF-16 code units. An emoji such as 😀 is two units,
so everything after it moves by two. `UTF16Len` counts the way Telegram
does, for your own checks against `MessageLimit` (4096) and `CaptionLimit`
(1024). Cuts never fall inside a surrogate pair.

## Splitting

`Options.Limit` (default 4096, minimum 64) bounds one part and
`Options.MaxParts` (default 4) the number of parts. A cut prefers a block
boundary, then a list item or line, then a space, and only then the hard
limit. Entities crossing a cut are clipped into both parts, so a code block
cut in the middle continues as a `pre` entity with the same language.

When the body does not fit, `Message.Truncated` is true and the last part
ends with a blank line and `Options.Continue` (default "…"), which is
cut to a quarter of the limit. Add a button or link to the full text
yourself if you have one.

## Code-block hooks

`Part.CodeBlocks` holds, for each part, the indexes into `Document.CodeBlocks()`
of the code blocks that start in it:

```go
doc := tgmarkdown.Parse(body)
blocks := doc.CodeBlocks()
for _, part := range doc.Render(tgmarkdown.Options{}).Parts {
    for _, i := range part.CodeBlocks {
        if blocks[i].Lang == "mermaid" {
            // attach a "View diagram" button to this part's message
        }
    }
}
```

Tables are not code blocks and are not listed.

## Captions

Use `Options{Limit: tgmarkdown.CaptionLimit, MaxParts: 1}` for a media
caption, and send `Entities` as `caption_entities`.
