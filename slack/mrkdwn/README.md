# slack/mrkdwn

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/slack/mrkdwn.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/slack/mrkdwn)

Safe Markdown to and from Slack mrkdwn: nothing in untrusted text can notify anybody, a link allowlist, hostile-input caps and block-aware splitting.

Slack reads mentions, `<!channel>`, dates and links wherever a literal `<`
starts them. Text written by a model or a user can hold any of these.
slack/mrkdwn parses Markdown with [goldmark](https://github.com/yuin/goldmark)
and escapes every `<`, `>` and `&` of the input, so the only `<` it writes
starts a link it built itself. It needs no Slack client.

## Install

```sh
go get github.com/aurimasniekis/go-x/slack/mrkdwn@latest
```

## Usage

```go
// Out: Markdown to mrkdwn, in messages of at most 4000 characters.
for _, text := range mrkdwn.Split(mrkdwn.FromMarkdown(answer), mrkdwn.MessageLimit) {
    // send text with any client; see "Sending" below
}

// Text that goes into a message of your own.
header := "*Ticket:* " + mrkdwn.Escape(title)

// In: a received message to Markdown, with names for mentions.
md := mrkdwn.ToMarkdown(event.Text, func(kind, id string) string {
    return names[id] // "" keeps the label or the ID
})
```

## Sending

Some send options make Slack read plain text again, and then `@here` or a
name in it can notify people:

- Do not set `parse=full` or `link_names`.
- With `chat.update`, set `parse=none`: it defaults to `client`.
- In Block Kit, set `verbatim: true` on `mrkdwn` text objects. Such an object
  holds at most 3000 characters, so split with `mrkdwn.Split(text, 3000)`.

## Guides

- [Formatting](docs/formatting.md): what each construct becomes in both directions, and what mrkdwn cannot show.
- [Sending safely](docs/sending.md): the guarantee, send options, links, splitting and hostile input.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
