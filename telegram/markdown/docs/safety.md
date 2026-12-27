---
title: Links and safety
weight: 20
summary: "The link allowlist, rewriting links with Options.Links, and the caps that bound the work a hostile body can cause."
---

Message bodies are untrusted. telegram/markdown never passes text to Telegram's
Markdown or HTML parsers, so the only injection surface left is links and
sheer size.

## Link policy

Every link and image destination goes through `Options.Links` at render time.
It returns the URL to use and true, or false to show the link's text without
a link. The default, `AllowedURL`, keeps absolute http and https URLs with a
host and no user info, and `mailto:` addresses, up to 2048 bytes; `javascript:`,
`data:`, `tg:`, `file:`, relative and malformed URLs are refused. A `www.` autolink
gets `http://`.

A custom policy wraps the default. This one maps an application's attachment
scheme to download URLs and refuses everything outside two hosts:

```go
links := func(raw string) (string, bool) {
    if id, ok := strings.CutPrefix(raw, "app://attachment/"); ok {
        return "https://files.example.com/" + id, true
    }
    u, ok := markdown.AllowedURL(raw)
    if !ok || !strings.HasPrefix(u, "https://docs.example.com/") {
        return "", false
    }
    return u, true
}
msg := doc.Render(markdown.Options{Links: links})
```

An empty or over-long URL returned by the policy is refused. The policy
runs once per link while rendering, so keep it cheap.

## Hostile-input caps

`Parse` bounds its work with `Limits` (set with `WithLimits`; zero fields keep
the defaults):

| Field | Default | Effect |
| ----- | ------- | ------ |
| Source | 128 KiB | longer bodies are cut (on a line end where possible) and marked truncated |
| Indent | 64 | the last column at which a quote, list or footnote can start; one further right is text |
| Markers | 16 | quotes, lists and footnotes opened on one line; further markers are text |
| Delimiters | 256 | emphasis delimiters in a paragraph, heading or table cell; with more, all of them are text |
| Brackets | 256 | link brackets in a paragraph, heading or table cell; with more, all of them are text |
| Footnotes | 256 | footnote definitions kept; later ones show as text |
| Cells | 4096 | empty cells added to table rows shorter than their header, per body; a table that needs more shows as text |
| Depth | 8 | nesting of quotes, lists and details; deeper content is lifted |
| InlineDepth | 6 | nesting of styles; deeper styles are dropped, their text stays |

The caps apply inside the parser, to the blocks it finds
([bounds.go](../bounds.go)), so they hold after any fence, quote or list, and
code is never changed by them.

Control characters are removed, invalid UTF-8 becomes U+FFFD and line ends
are normalised. Rendering is bounded by the document: at most `MaxParts` parts,
and tables wider than `TableWidth` are replaced by a note. The tests run
bodies that froze other renderers (unclosed links, nested emphasis, deep
quotes, huge tables) and a fuzz test checks that every output satisfies
Telegram's entity rules.
