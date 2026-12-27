---
title: Inbound messages
weight: 30
summary: "Convert a received Telegram text and its entities back to Markdown, and what is dropped."
---

`FromEntities(text, entities)` rebuilds Markdown from a message a user
sent, for example to store it or to hand it to a model:

```go
md := markdown.FromEntities(msg.Text, msg.Entities)
```

- Bold, italic, strikethrough, inline code, `pre` (with language) and block
  quotes (also expandable) keep their meaning.
- `text_link` entities become links when `AllowedURL` accepts the URL;
  `url` and `email` entities become autolink-style links, and @mentions link
  to t.me.
- Spoilers, underline, custom emoji, hashtags, commands and every unknown
  type become plain text.
- Code entities side by side become one code span, and a style inside the same
  style is dropped.
- Plain runs have their Markdown metacharacters escaped, so the text reads
  back as it was typed, including list-like line starts and indentation.
- A `!` directly before a link is written as `\!`, so the link stays a link and
  doesn't read as an image.

Entities are untrusted. Out-of-range, empty, overlapping and illegally nested
entities are ignored, offsets inside a surrogate pair are widened to whole
characters, at most 1000 entities are read, and the function never panics.
The output parses again with `Parse` to the same text and entities for the
supported types.
