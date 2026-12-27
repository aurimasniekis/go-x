---
title: Sending safely
weight: 20
summary: "Why untrusted text cannot notify anybody, the send options that would break that, links, splitting and hostile input."
---

## The guarantee

Slack reads a control sequence only where a literal `<` starts it. Both
`FromMarkdown` and `Escape` write `<`, `>` and `&` of their input as
`&lt;`, `&gt;` and `&amp;`. The only other `<` starts a link that
`FromMarkdown` built from an allowed URL ([render.go](../render.go),
`writeLink`). This holds in text, link labels and targets, inline code and
code blocks, and it does not depend on formatting being rendered as intended.

Mentions that your application wants to send are its own: append them to the
converted text, never to the input.

```go
text := "<@" + reviewerID + "> " + mrkdwn.FromMarkdown(answer)
```

## Send options

The guarantee covers how Slack reads the text, not options that make it
rewrite plain text into mentions:

| Where | Setting |
| ----- | ------- |
| `chat.postMessage` and other methods taking `parse` | leave unset or `none`, never `full` |
| `chat.update` | set `parse=none`: the default there is `client` |
| `link_names` | leave unset or false |
| Block Kit `mrkdwn` text objects | `verbatim: true` |

See Slack's [formatting documentation](https://docs.slack.dev/messaging/formatting-message-text).
Slack's own link previews are separate: turn off `unfurl_links` and
`unfurl_media` if a link in untrusted text should not be fetched.

## Links

Only absolute `http` and `https` URLs with a host and no user info, and
`mailto` addresses, up to 2048 bytes, become links. `<`, `>`, `|`, spaces,
quotes, backticks, control and other invisible characters are
percent-encoded. A link's label can say anything, including another URL, so
an allowed link is not a trusted one. A custom link policy is not offered yet.

## Splitting

`Split(text, limit)` returns parts of at most `limit` characters (code
points); 0 means `MessageLimit` (4000) and anything under `MinLimit` (16)
is raised to it. A Block Kit text object holds at most 3000 characters: pass
3000 when the parts go into blocks.

- A `<…>` sequence and an `&amp;`, `&lt;` or `&gt;` escape are never cut.
- A code block that fits a part moves to it whole. A longer one is cut at
  lines where possible, closed and reopened; the fences count.
- A link too long for one part (more than `limit`, or `limit` - 8 inside a
  code block) becomes plain text: `<` and `>` are escaped and it is cut like
  other text. A mention of your own that is longer than that is defused the
  same way, which only happens with limits of a few dozen characters.
- Only spaces and line breaks at a cut are dropped, not the indentation of a
  line. Styles and quotes that cross a cut are not reopened.

## Hostile input

`FromMarkdown` and `ToMarkdown` convert at most `MaxSource` (128 KiB)
and end a longer body with `…`. `FromMarkdown` also bounds the work inside the
parser ([bounds.go](../bounds.go)): where a list, quote or footnote can start,
how many open on one line, emphasis delimiters and brackets in one block,
footnote definitions and the empty cells that fill short table rows. It caps
the bytes of link targets (a reference definition can repeat a long URL) and
the nesting depth it shows. Beyond a cap, text is shown flatter or literally.
`Split` reads its whole input in linear time.
