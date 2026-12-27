---
title: Formatting
weight: 10
summary: "What each Markdown construct becomes in Slack, what a received message becomes in Markdown, and what mrkdwn cannot show."
---

## Markdown to mrkdwn

`FromMarkdown` reads CommonMark with the GFM extensions and footnotes
([render.go](../render.go)).

| Markdown | mrkdwn |
| -------- | ------ |
| `**bold**`, `*italic*`, `~~strike~~` | `*bold*`, `_italic_`, `~strike~` |
| heading | a bold line |
| inline code | inline code; code holding a backtick is plain text |
| fenced or indented code | a code block, without the language |
| `[text](url)` | `<url\|text>`, or the text alone when the URL is refused |
| image | `🖼 alt`, linked when the URL is allowed |
| lists and task lists | `•` or numbers, `☐` and `☑`, four spaces per level |
| quote | lines starting with `>`; nested quotes become one |
| table | aligned text in a code block |
| footnote | `[1]`, and the notes after a `———` line |
| raw HTML | shown as written |
| soft line break | a space |

Code blocks are never quoted or indented: inside a quote or a list they stand
on their own lines.

## What mrkdwn cannot do

- Slack has no escape for formatting characters. Literal `*`, `_`, `~` or
  a backtick, also from a backslash escape in the Markdown, can still format
  text. This never creates a mention or a link.
- Slack shows a style only when its delimiters are at word boundaries, so
  `un**believ**able` shows the asterisks.
- Three backticks in ordinary text or inside code would open or close a code
  block, so a zero-width space is put between them. Copied code then holds that
  character.

## Received messages to Markdown

`ToMarkdown` takes the `text` of a message as Slack delivers it, with
`&amp;`, `&lt;` and `&gt;` escapes ([inbound.go](../inbound.go)).

| mrkdwn | Markdown |
| ------ | -------- |
| `<@U1>`, `<@U1\|label>` | `@name` |
| `<#C1>` | `#name` |
| `<!subteam^S1>` | `@name` |
| `<!here>`, `<!channel>`, `<!everyone>` | `@here`, `@channel`, `@everyone` |
| `<!date^…\|fallback>` | the fallback, linked when the date has an allowed link |
| `<url\|label>`, `<url>` | `[label](url)`, `<url>` |
| `*bold*`, `_italic_`, `~strike~` | `**bold**`, `*italic*`, `~~strike~~` |
| `>` and `>>>` | block quotes |
| `•`, `◦`, `-`, `1.` lines | lists |
| line breaks | hard line breaks |

Text, labels and names that would start a heading, a list, a rule or a code
block at the start of a line or of a list item are escaped. A line or item of
which nothing is left, such as a date without a fallback, is dropped. A date
link without a fallback is written as `<url>`.

A `!` directly before a link is escaped, so that the link is not an image. A
zero-width space follows the `@` of a mention that directly follows text, so
that the two do not read as an e-mail address. A link label of `x`, `X` or a
space at the start of a list item is written as a character reference, so that
it is not a task box.

The name function gets a kind (`KindUser`, `KindChannel` or
`KindUserGroup`) and an ID. What it returns is treated as untrusted: it is
put on one line, cut at 200 characters and escaped. A zero-width space is put
into it where it would read as a bare URL or an e-mail address, and in code
its backticks become `'`. Once the returned names hold 128 KiB, the function is
not called again. When it returns `""`, is not called or is nil, the mention's
own label is used, else the ID.

A link keeps its URL and label through `ToMarkdown` and `FromMarkdown`.
