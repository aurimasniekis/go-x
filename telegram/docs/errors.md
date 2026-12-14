---
title: Errors and retries
weight: 30
summary: "What each error type means, which failures to retry and how long to wait, and how the bot token is kept out of errors and logs."
---

> **Deprecated:** this module moved to `github.com/aurimasniekis/go-x/telegram/bot`;
> it gets no further updates. `telegram/bot` is not released yet.

## Error types

| Error | When | Retry? |
| ----- | ---- | ------ |
| `ErrInvalidToken`, `ErrInvalidBaseURL` | `New` refused its input | no: fix the configuration |
| `ErrInvalidRequest` (wrapped) | a parameter was refused before sending | no |
| `*Error`, code 429 (`ErrRateLimited`) | Telegram rate limits the bot | after `RetryAfter` |
| `*Error`, 3xx or other 4xx | bad request, unauthorized, forbidden, not found, conflict | no |
| `*Error`, 5xx or 2xx | Telegram or a proxy failed, or the answer did not decode | yes, with a backoff |
| `*TransportError` | connection, TLS, timeout, cancellation | yes, with a backoff |
| `ErrTooLarge` (wrapped) | `Download` exceeded the limit | no |

`IsPermanent(err)` is true exactly for the "no" rows, and
`RetryAfter(err)` reports the rate-limit row:

```go
_, err := bot.SendMessage(ctx, params)
if wait, limited := telegram.RetryAfter(err); limited {
    return retryAt(time.Now().Add(max(wait, time.Second)))
}
if telegram.IsPermanent(err) {
    return drop(err)
}
if err != nil {
    return retryWithBackoff(err)
}
```

`RetryAfter` returns zero when Telegram did not say how long to wait; use
your own delay then. Both functions see through wrapping, so they work on
errors your code has wrapped with `fmt.Errorf("...: %w", err)`.

A request that ended in a `*TransportError` may still have reached
Telegram: a retried `sendMessage` can deliver the message twice.

## Branching on causes

Telegram documents that error codes and descriptions may change; branch on
these rather than on text:

- `ErrUnauthorized` (401): the token is wrong or was revoked in BotFather.
- `ErrForbidden` (403): the user blocked the bot, or it was removed from
  the group. Stop sending to that chat.
- `ErrConflict` (409): `getUpdates` while a webhook is set, or two
  pollers for one bot.
- `ErrNotModified`: an edit that changes nothing; usually success.
- `Error.MigrateToChatID`: a group became a supergroup; store the new ID
  and send again.
- `errors.Is(err, context.Canceled)` and `context.DeadlineExceeded` work
  on transport errors; `TransportError.Timeout()` reports timeouts.

## The token stays out of errors

The bot token is in every request URL, and net/http prints the URL in its
errors, so a careless client leaks the token into logs. This package:

- strips the `*url.Error` wrapper from transport errors and, when the
  remaining text still contains the token, its secret half or the webhook
  secret token, replaces it with a redacted stand-in that keeps
  `errors.Is` for context errors and `Timeout()`;
- redacts the same values from Telegram's descriptions, replaces control
  characters and cuts descriptions to 256 bytes;
- never puts response bodies that are not Bot API answers into errors;
- logs (`WithLogger`) only the method, the HTTP status and the duration.

`Client.Call` cannot know which of its parameters are secret: do not pass
secrets other than the token through it.
