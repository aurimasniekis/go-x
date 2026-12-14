---
title: Send queue
weight: 70
summary: "Send through telegram/sendqueue to stay inside Telegram's flood control: priorities, coalescing, 429 pauses, blocked chats, bounds, multi-call sends and testing with a fake clock."
---

> **Deprecated:** this module moved to `github.com/aurimasniekis/go-x/telegram/bot`;
> it gets no further updates. `telegram/bot` is not released yet.

Telegram limits a bot to about 30 messages a second overall, about one a
second per private chat (with short bursts) and 20 a minute per group. A bot
that ignores this gets 429 answers and, if it keeps going, longer and longer
bans. `telegram/sendqueue` sits between your code and the client so that
every message, edit and delete is paced.

```go
bot, _ := telegram.New(token)
q, err := sendqueue.New(bot,
    sendqueue.WithOnBlocked(func(chatID int64) { /* record that the user blocked the bot */ }),
    sendqueue.WithObserver(func(e sendqueue.Event) { /* metrics */ }),
)
if err != nil {
    return err // wraps sendqueue.ErrInvalidOption
}

go q.Run(ctx) // returns when ctx ends, after dropping what is queued

err = q.Enqueue(sendqueue.Message{
    ChatID:   chatID,
    Priority: sendqueue.Urgent,
    Send: func(ctx context.Context, c *telegram.Client) error {
        _, err := c.SendMessage(ctx, &telegram.SendMessageParams{ChatID: chatID, Text: "Deploy?"})
        return err
    },
    Done: func(err error) { /* nil: Telegram accepted it */ },
})
```

`Enqueue` never blocks on the network. If it returns an error, the message
was not queued and `Done` will not be called; otherwise `Done` is called
exactly once.

## Priorities

`Interactive` (a callback answer), `Urgent`, `Normal`, `Low` (edits) and
`Bulk` (digests). The queue sends the most urgent message among the chats
whose buckets allow a send, oldest first within a class. A quarter of the
workers are kept for `Interactive` messages, so long multi-call sends cannot
delay a callback answer. Priority is strict: under sustained more urgent
load, `Low` and `Bulk` messages can wait indefinitely, so do not use them
for anything that must go out. One call per chat is in flight at a time, so a
chat's messages keep their order within a class.

## Coalescing

A message with a `Key` replaces a still-queued message with the same chat and
key: the queued message's `Done` gets `ErrCoalesced`, and the new one takes
its place in the queue (when the priority is the same). Use it for status
cards that you update faster than they can be sent. A message that is
already in flight is never replaced; the newer one is queued after it.

## Rate limit answers and retries

A 429 pauses the chat for `retry_after` (at least a second), or every chat
when the answer is global: a call without a chat, or a second chat got a 429
within a second of another's (Telegram does not say which limit it hit).
5xx answers and transport failures are retried after 1, 2 and 4 seconds.
A global pause is capped at `MaxGlobalPause` (5 minutes) so one odd answer
cannot silence the bot for days; a chat-level pause is not capped.
Every message is retried at most `MaxRetries` (3) times; then `Done` gets
the last error. Permanent errors are not retried.

## Blocked chats

A 403 marks the chat blocked: its queued messages get `ErrBlocked`,
`WithOnBlocked` is called once and `Enqueue` refuses the chat with
`ErrBlocked`. When the user writes to the bot again, call
`q.SetBlocked(chatID, false)`; at start, call `q.SetBlocked(chatID, true)`
for the chats you recorded as blocked.

## Bounds and the overflow notice

`Limits.QueueTotal` and `Limits.QueuePerChat` bound the queue. When one is
reached, the oldest message of the least urgent class is dropped
(`ErrQueueFull` to its `Done`); a newcomer that is less urgent than
everything queued is refused with `ErrQueueFull` instead; a refused message
is still the caller's, so it gets no notice. A chat that lost queued
messages gets one overflow notice, "N updates - open the app" by default
(`WithOverflow` changes it). Change limits at run time with `SetLimits`.

## Messages that need several calls

A `SendFunc` that makes more than one call, such as an album and a caption,
calls `sendqueue.Take(ctx)` before each call after the first. The dispatch
paid for the first call; `Take` waits for a token of the chat and of the
global bucket and returns the context's error if `ctx` ends first. Outside a
`SendFunc` it returns `ErrInvalidMessage`.

## Stopping

When the context given to `Run` ends, the calls in flight are cancelled
(their `Done` gets `ErrClosed` wrapping the cause), everything still
queued gets `ErrClosed`, and `Run` returns nil. A second `Run` returns
`ErrRunning`; after the queue stopped, `Run` and `Enqueue` return
`ErrClosed`. `Done`, `OnBlocked`, the overflow builder and the observer
are never called under the queue's lock, so they may call back into it.

## Testing

Pass a `clock.Fake` to `WithClock` and the same clock to
`telegramtest.WithClock`: the fake server's buckets then 429 any send that
came too early, and no test sleeps. Move the clock to the deadline of the
timer the queue is waiting for (`clock.Fake.AwaitWaiters` tells you when it
waits):

```go
fk := clock.NewFake(time.Unix(1_700_000_000, 0))
srv := telegramtest.New(t, telegramtest.WithClock(fk.Now))
bot, _ := telegram.New(srv.Token(), telegram.WithBaseURL(srv.URL()))
q, _ := sendqueue.New(bot, sendqueue.WithClock(fk))
```
