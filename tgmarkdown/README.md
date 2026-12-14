# tgmarkdown

> **Deprecated:** this module moved to `github.com/aurimasniekis/go-x/telegram/markdown`;
> it gets no further updates. Use `telegram/markdown`, which has the same API.

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/tgmarkdown.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/tgmarkdown)

Safe Markdown to Telegram message entities: GFM parsed into a small AST, UTF-16 entity offsets, block-aware splitting, a link allowlist, hostile-input caps and entities back to Markdown.

Telegram's MarkdownV2 and HTML parse modes make every untrusted character a
potential escaping bug. tgmarkdown never uses them: it parses Markdown with
[goldmark](https://github.com/yuin/goldmark) and emits plain text plus
`telegram.MessageEntity` values (from the [telegram](../telegram/) module) with
UTF-16 offsets.

## Install

```sh
go get github.com/aurimasniekis/go-x/tgmarkdown@latest
```

## Usage

```go
doc := tgmarkdown.Parse(body) // never fails, caps hostile input
msg := doc.Render(tgmarkdown.Options{
    Limit:    tgmarkdown.MessageLimit, // UTF-16 units per message
    MaxParts: 4,
    Continue: "… continued in the app",
})
for _, part := range msg.Parts {
    _, err := bot.SendMessage(ctx, telegram.SendMessageParams{
        ChatID:   chatID,
        Text:     part.Text,
        Entities: part.Entities,
    })
    // handle err
}
```

- Long bodies are split at block boundaries; entities crossing a cut are
  clipped into both parts. `Message.Truncated` tells when the body did not fit.
- `Options.Links` decides which URLs become links. The default `AllowedURL`
  keeps http, https and mailto only; a refused link is shown as its text.
- `FromEntities(text, entities)` converts a received message back to Markdown.
- `Limits` (with `WithLimits`) caps source size, nesting and delimiter
  counts, so hostile input costs bounded time.

## Guides

- [Rendering and splitting](docs/rendering.md): what each Markdown construct becomes, limits, parts and code-block hooks.
- [Links and safety](docs/safety.md): the link policy, rewriting links, hostile-input caps.
- [Inbound messages](docs/inbound.md): converting received text and entities back to Markdown.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
