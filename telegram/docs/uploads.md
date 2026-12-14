---
title: Uploads, topics and chat management
weight: 50
summary: "Send documents, photos and albums with multipart uploads, reply markup (inline keyboard, ForceReply), forum topics and ErrTopicGone, and the chat-management methods."
---

> **Deprecated:** this module moved to `github.com/aurimasniekis/go-x/telegram/bot`;
> it gets no further updates. `telegram/bot` is not released yet.

## Upload files

`SendDocument`, `SendPhoto` and `SendMediaGroup` send
`multipart/form-data`. A file is an `InputFile`:

```go
// New upload: the reader is streamed, never buffered whole.
f, err := os.Open("report.pdf")
if err != nil {
    return err
}
defer f.Close()
msg, err := bot.SendDocument(ctx, &telegram.SendDocumentParams{
    ChatID:   chatID,
    Document: telegram.UploadFile("report.pdf", f),
    Caption:  "Weekly report",
})

// A file Telegram already has (file_id), or a public URL it fetches.
_, err = bot.SendPhoto(ctx, &telegram.SendPhotoParams{
    ChatID: chatID,
    Photo:  telegram.FileRef(fileID),
})
```

- The zero `InputFile` is invalid: the method returns `ErrInvalidRequest`
  without sending anything. So does a nil reader or an empty reference.
- A reader is consumed by the call; create a new `InputFile` to retry. A
  reader that fails mid-upload fails the call with a `*TransportError`,
  which is not permanent.
- Telegram's limits apply: photos up to 10 MB, other files up to 50 MB on
  the public Bot API.

### Albums

`SendMediaGroup` takes 2-10 `InputMedia` items. Uploads are attached as
parts `file0`, `file1`, ... and named in the `media` field as
`attach://file0`; references are sent as they are.

```go
msgs, err := bot.SendMediaGroup(ctx, &telegram.SendMediaGroupParams{
    ChatID: chatID,
    Media: []telegram.InputMedia{
        {Type: telegram.InputMediaPhoto, Media: telegram.UploadFile("a.png", a), Caption: "Before"},
        {Type: telegram.InputMediaPhoto, Media: telegram.FileRef(fileID)},
    },
})
```

Documents and audio files can only be grouped with their own kind.

## Reply markup

`SendMessageParams.ReplyMarkup` and the media methods take a
`telegram.ReplyMarkup`: an `*InlineKeyboardMarkup` or a `*ForceReply`
(nil sends none). Buttons can carry `CallbackData`, `URL`, `WebApp` or
`CopyText`, and a `Style` (`ButtonStylePrimary`, `ButtonStyleSuccess`,
`ButtonStyleDanger`). Editing accepts inline keyboards only:
`EditMessageText` and `EditMessageReplyMarkup` take an
`*InlineKeyboardMarkup`, and an empty one removes the buttons.

## Forum topics

```go
topic, err := bot.CreateForumTopic(ctx, &telegram.CreateForumTopicParams{ChatID: chatID, Name: "Deploys"})
// post into it with SendMessageParams.MessageThreadID = topic.MessageThreadID
_, err = bot.SendMessage(ctx, &telegram.SendMessageParams{ChatID: chatID, MessageThreadID: topic.MessageThreadID, Text: "Started"})
if telegram.IsTopicGone(err) {
    // the topic was deleted: create a new one and store its ID
}
```

`EditForumTopic` renames a topic or changes its icon (a pointer to the empty
string removes the icon). `IsTopicGone` (`errors.Is(err, ErrTopicGone)`)
matches "message thread not found", `TOPIC_DELETED` and
`TOPIC_ID_INVALID`; a closed topic (`TOPIC_CLOSED`) is not gone.

## Chat management

| Method | Bot API method |
| ------ | -------------- |
| `EditMessageReplyMarkup` | `editMessageReplyMarkup` |
| `DeleteMessage`, `DeleteMessages` (1-100 IDs) | `deleteMessage`, `deleteMessages` |
| `GetChat`, `LeaveChat` | `getChat`, `leaveChat` |
| `PinChatMessage`, `UnpinChatMessage` | `pinChatMessage`, `unpinChatMessage` |
| `GetWebhookInfo` | `getWebhookInfo`; its URL can hold a secret path, so `WebhookInfo` hides it from `fmt` and `slog` |
| `SetMyCommands` with `BotCommand` and optional `BotCommandScope` | `setMyCommands` |
| `SetChatMenuButton` with `MenuButton` | `setChatMenuButton` |

Membership changes of the bot itself arrive as `Update.MyChatMember`
(request `UpdateMyChatMember` in `AllowedUpdates`).

## Stalled readers

An upload honors its context even when the source reader stalls: the call
returns a `*TransportError` wrapping the context error. The goroutine
blocked inside the reader's `Read` stays until that `Read` returns, so use
a reader that honors its own deadline or close (a pipe or network stream
you can close).
