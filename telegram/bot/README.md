# telegram/bot

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/telegram/bot.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/telegram/bot)

A minimal client for the [Telegram Bot API](https://core.telegram.org/bots/api):
send and edit messages with inline keyboards or forced replies, upload
documents, photos and albums, manage forum topics and chats, answer button
taps, receive updates by long polling or webhook, and download files. Errors never
contain the bot token, redirects are never followed, and every failure can
be sorted into permanent, rate-limited and worth retrying. The client uses only the
standard library; the `sendqueue` subpackage adds the `clock` and `backoff`
modules.

## Install

```sh
go get github.com/aurimasniekis/go-x/telegram/bot@latest
```

## Usage

```go
api, err := bot.New(token) // bot.WithBaseURL(...) for a self-hosted Bot API server
if err != nil {
    return err // bot.ErrInvalidToken: not "<bot id>:<secret>"
}

msg, err := api.SendMessage(ctx, &bot.SendMessageParams{
    ChatID:    chatID,
    Text:      "<b>Deploy</b> to production?",
    ParseMode: bot.ParseModeHTML,
    ReplyMarkup: &bot.InlineKeyboardMarkup{InlineKeyboard: [][]bot.InlineKeyboardButton{{
        {Text: "Approve", CallbackData: "approve"},
        {Text: "Deny", CallbackData: "deny"},
    }}},
})
switch wait, limited := bot.RetryAfter(err); {
case err == nil:
    // msg.MessageID identifies the message for EditMessageText
case limited:
    // retry after wait (Telegram's retry_after)
case bot.IsPermanent(err):
    // bad request, blocked by the user (bot.ErrForbidden), revoked token, ...
default:
    // network failure or 5xx: retry with a backoff
}
```

Receive updates with `GetUpdates` (long polling) or a webhook registered
with `SetWebhook` and checked with `CheckSecretToken`; answer every
callback query with `AnswerCallbackQuery`. `SendDocument`, `SendPhoto` and
`SendMediaGroup` upload files (`UploadFile`, `FileRef`), `CreateForumTopic`
and `IsTopicGone` handle forum topics, and `ReplyMarkup` accepts an inline
keyboard or a `ForceReply`. `Client.Call` reaches any Bot
API method without a typed wrapper.

## Behavior

- **Token safety**: the token appears only in request URLs. Transport
  errors lose the URL net/http puts in them, server text is redacted, and
  a webhook secret token given to `SetWebhook` is redacted too. The token
  and base URL are validated, so neither can add path segments, a query or
  a fragment.
- **No redirects**: the client is copied and never follows a redirect,
  which could carry the token to another host. Plain http is accepted only
  for loopback base URLs.
- **Bounded**: answers are read up to 16 MiB, downloads up to 20 MiB by
  default (`WithMaxDownloadSize`), error descriptions are cut to 256 bytes.
- **No hidden timeouts**: the default HTTP client has no timeout; bound
  every call with its context.
- **Not included**: inline mode, payments, games, and the hundreds of other
  methods; use `Call` with your own types.

The guides cover [updates and webhooks](docs/updates.md),
[errors and retries](docs/errors.md), [files](docs/files.md),
[uploads, topics and chat management](docs/uploads.md) and
[testing](docs/testing.md).

## Sending without hitting flood control

`telegram/bot/sendqueue` is an outbound queue that keeps a bot inside Telegram's
rate limits: a global bucket and one per chat or group, priorities, one call
in flight per chat, coalescing by key, pauses on 429, blocked-chat handling
and bounded queues with an overflow notice. It needs the `clock` and
`backoff` modules; see the [send queue guide](docs/sendqueue.md).

```go
q, _ := sendqueue.New(api)
go q.Run(ctx)

_ = q.Enqueue(sendqueue.Message{
    ChatID:   chatID,
    Priority: sendqueue.Normal,
    Key:      "build-42", // a newer message with this key replaces a queued one
    Send: func(ctx context.Context, c *bot.Client) error {
        _, err := c.SendMessage(ctx, &bot.SendMessageParams{ChatID: chatID, Text: "built"})
        return err
    },
})
```

## Testing your bot

`telegram/bot/bottest` is a fake Bot API server for tests. It enforces the
documented limits (4,096 UTF-16 units of text, 64 bytes of callback data,
`web_app` buttons only in private chats), answers 429 with `retry_after`
from token buckets that read a clock you control, delivers updates by
`getUpdates` or webhook, simulates forum topics and records every call:

```go
srv := bottest.New(t)
api, _ := bot.New(srv.Token(), bot.WithBaseURL(srv.URL()))
_, _ = api.SendMessage(t.Context(), &bot.SendMessageParams{ChatID: 7, Text: "hello"})
msgs := srv.Messages(7)
```

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md). See the repository's
[versioning policy](https://aurimasniekis.github.io/go-x/docs/versioning/).
