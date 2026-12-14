---
title: Testing
weight: 60
summary: "Test code that talks to Telegram against the telegramtest fake Bot API server: limits, 429 retry_after with a fake clock, updates, webhooks, topics and injected failures."
---

> **Deprecated:** this module moved to `github.com/aurimasniekis/go-x/telegram/bot`;
> it gets no further updates. `telegram/bot` is not released yet.

The `telegram/telegramtest` package is a fake Bot API server for tests.
It runs on a loopback port, needs no token or network, and enforces the
limits that make real bots fail, so a client that ignores them fails its
tests instead of production.

```go
func TestGreets(t *testing.T) {
    srv := telegramtest.New(t) // stops at test cleanup
    bot, err := telegram.New(srv.Token(), telegram.WithBaseURL(srv.URL()))
    if err != nil {
        t.Fatal(err)
    }

    _, err = bot.SendMessage(t.Context(), &telegram.SendMessageParams{ChatID: 7, Text: "hello"})
    if err != nil {
        t.Fatal(err)
    }
    if got := srv.Messages(7); len(got) != 1 || got[0].Text != "hello" {
        t.Fatalf("messages = %+v", got)
    }
}
```

`srv.Token()` is random for each server. Pass the token and `srv.URL()`
to whatever builds your client; the package never needs the real API.

## Limits it enforces

- Message text 1-4096 and captions up to 1024 **UTF-16 code units**: an
  emoji counts as two. The fake does not parse `parse_mode`, so it counts
  the text as sent.
- Entities inside the text, nested properly; `pre` and `code` hold no other
  entity.
- Callback data 1-64 **bytes**; exactly one action per inline button;
  `web_app` buttons only in private chats.
- Albums of 2-10 items, documents only with documents; uploads up to 50 MB
  (photos 10 MB); `getFile` up to 20 MB; `answerCallbackQuery` text up to 200
  units; messages older than 48 hours cannot be deleted.

A refused call answers 400 (or 413) in Telegram's envelope, so
`telegram.IsPermanent` is true for it.

## Rate limits without sleeping

Sends draw from token buckets: about one message per second per private
chat with a burst of three, 20 per minute per group and 30 per second
overall. Change them with `WithLimits`, or turn them off with
`Limits{Disabled: true}`. The buckets read the clock you pass to
`WithClock`, so you control time:

```go
now := time.Unix(1_700_000_000, 0)
srv := telegramtest.New(t, telegramtest.WithClock(func() time.Time { return now }))
// ... three sends pass, the fourth fails:
wait, _ := telegram.RetryAfter(err) // 1s, from parameters.retry_after
now = now.Add(wait)                 // the next send passes
```

Without `WithClock` the fake uses `time.Now`. Pass `fake.Now` of the `clock`
module's `Fake` if you already have one. A media group counts as one send.

## Failures on demand

- `srv.FailNext("sendMessage", 429, "Too Many Requests: retry after 30", 30)`
  fails the next call of a method with the code, description and
  `retry_after` you choose. Failures queue per method.
- `srv.Block(chatID)` makes sends to a chat fail with 403, so
  `errors.Is(err, telegram.ErrForbidden)` holds; `Unblock` undoes it.
- `srv.Calls("sendMessage")` returns every request, accepted or refused,
  with its parameters, uploaded files and HTTP status.

## Updates and webhooks

`PushUpdate` queues an update for `GetUpdates`, which long-polls and
forgets what the next `Offset` confirms; a callback query in it can then be
answered once. `getUpdates` fails with 409 (`telegram.ErrConflict`) while a
webhook is set, as Telegram does.

For a webhook, register a realistic https URL with `SetWebhook` and give the
fake `WithWebhookTarget` with your handler's `httptest` URL: `Deliver` posts
the update there with the registered secret token in
`telegram.SecretTokenHeader` and returns the status. `DeliverRaw` sends any
body and secret, for a wrong secret or a malformed update. A non-2xx answer
shows up as `LastErrorMessage` in `GetWebhookInfo`.

## Forum topics

`CreateForumTopic` and `EditForumTopic` work against the fake. To test how
your code reacts when topics go away:

- `srv.DeleteTopic(chat, thread)` makes sends to it fail with "message
  thread not found" (`telegram.IsTopicGone`); `CloseTopic` fails them with
  `TOPIC_CLOSED`.
- `srv.GoneTopics(chat)` does the same for every topic of the chat.
- `srv.DisableTopics(chat)` makes `CreateForumTopic` fail as in a chat that
  is not a forum; `srv.SetBotTopics` sets what `GetMe` reports.

## Files users sent

`srv.AddFile("report.pdf", content, 0)` returns a file ID that `GetFile` and
`Download` serve. Pass nil content and a size to test the 20 MB limit
without allocating it. Uploads from your code are kept: `srv.FileContent(id)`.

## What it is not

The fake is written from the Bot API documentation, not from observation of
the real service, so a pass is simulated evidence only. Error descriptions
follow Telegram's where known; branch on codes and the `errors.Is` matches of
the telegram package, not on text. Only the methods listed in the package
documentation exist; others answer 404.
