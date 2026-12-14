---
title: Updates and webhooks
weight: 20
summary: "Receive updates by long polling with GetUpdates or by webhook with SetWebhook and CheckSecretToken, confirm them with offsets, and answer button taps."
---

> **Deprecated:** this module moved to `github.com/aurimasniekis/go-x/telegram/bot`;
> it gets no further updates. `telegram/bot` is not released yet.

A bot receives updates (new messages, button taps, ...) in one of two
ways, never both at once: Telegram refuses `getUpdates` while a webhook is
set, with an `*Error` that matches `ErrConflict`.

## Long polling

`GetUpdates` holds the request open for up to `Timeout` when there is
nothing new. Pass the last `UpdateID` handled plus one as `Offset`:
asking for it confirms every earlier update, and Telegram forgets them.

```go
func poll(ctx context.Context, bot *telegram.Client, handle func(telegram.Update)) error {
    var offset int64 // keep it in storage to survive restarts without repeats
    for {
        updates, err := bot.GetUpdates(ctx, telegram.GetUpdatesParams{
            Offset:         offset,
            Timeout:        50 * time.Second,
            AllowedUpdates: []string{telegram.UpdateMessage, telegram.UpdateCallbackQuery},
        })
        switch wait, limited := telegram.RetryAfter(err); {
        case ctx.Err() != nil:
            return ctx.Err()
        case errors.Is(err, telegram.ErrConflict):
            return err // a webhook is set, or another process polls with this token
        case limited:
            time.Sleep(wait)
            continue
        case err != nil:
            time.Sleep(5 * time.Second) // or a backoff policy
            continue
        }
        for _, u := range updates {
            handle(u)
            offset = u.UpdateID + 1
        }
    }
}
```

- The HTTP client must not time out before `Timeout`: the default client
  has no timeout; a client given with `WithHTTPClient` needs a
  `Timeout` comfortably above the long-poll timeout, or none.
- `AllowedUpdates` is remembered by Telegram: nil keeps the previous
  list, an empty non-nil list asks for every kind.
- Call `DeleteWebhook` once before polling if a webhook may be set.

## Webhooks

Register the URL once (at deployment, not on every start) with a secret
token, then check the token on every request:

```go
secret := rand.Text() // crypto/rand: 26 characters Telegram accepts
err := bot.SetWebhook(ctx, &telegram.SetWebhookParams{
    URL:            "https://bot.example.com/telegram",
    SecretToken:    secret,
    AllowedUpdates: []string{telegram.UpdateMessage, telegram.UpdateCallbackQuery},
})

http.HandleFunc("POST /telegram", func(w http.ResponseWriter, r *http.Request) {
    if !telegram.CheckSecretToken(r, secret) {
        http.Error(w, "forbidden", http.StatusForbidden)
        return
    }
    var u telegram.Update
    if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&u); err != nil {
        http.Error(w, "bad update", http.StatusBadRequest)
        return
    }
    enqueue(u) // answer quickly; Telegram redelivers on errors and timeouts
})
```

- `SetWebhook` refuses, without sending anything, a URL that is not an
  absolute https URL and a secret token outside 1-256 characters of
  `A-Z a-z 0-9 _ -`; the error matches `ErrInvalidRequest`.
- `CheckSecretToken` compares in constant time, and fails when the
  header is missing or repeated, or the secret is empty.
- Telegram redelivers an update until it gets a 2xx answer, so the same
  `UpdateID` can arrive more than once: deduplicate when the effect must
  happen once.

## Button taps

Every `CallbackQuery` needs an answer, or the user's app shows a spinner
until it gives up. Answer first, then do the work:

```go
if q := u.CallbackQuery; q != nil {
    _ = bot.AnswerCallbackQuery(ctx, &telegram.AnswerCallbackQueryParams{
        CallbackQueryID: q.ID,
        Text:            "Approved",
    })
    if q.Message != nil {
        _, err := bot.EditMessageText(ctx, &telegram.EditMessageTextParams{
            ChatID:      q.Message.Chat.ID,
            MessageID:   q.Message.MessageID,
            Text:        "Approved by " + q.From.FirstName,
            ReplyMarkup: &telegram.InlineKeyboardMarkup{}, // remove the buttons
        })
        if errors.Is(err, telegram.ErrNotModified) {
            err = nil // a redelivered tap edited it already
        }
    }
}
```

`CallbackQuery.Data` comes from the button's `CallbackData` (1-64 bytes)
and is chosen by whoever sent the message, but the user's app can send any
value: validate it like any other input.
