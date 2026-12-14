---
title: Uploads, topics and chat management
weight: 50
summary: "Send documents, photos and albums with multipart uploads, reply markup (inline keyboard, ForceReply), forum topics and ErrTopicGone, and the chat-management methods."
---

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
msg, err := api.SendDocument(ctx, &bot.SendDocumentParams{
    ChatID:   chatID,
    Document: bot.UploadFile("report.pdf", f),
    Caption:  "Weekly report",
})

// A file Telegram already has (file_id), or a public URL it fetches.
_, err = api.SendPhoto(ctx, &bot.SendPhotoParams{
    ChatID: chatID,
    Photo:  bot.FileRef(fileID),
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
msgs, err := api.SendMediaGroup(ctx, &bot.SendMediaGroupParams{
    ChatID: chatID,
    Media: []bot.InputMedia{
        {Type: bot.InputMediaPhoto, Media: bot.UploadFile("a.png", a), Caption: "Before"},
        {Type: bot.InputMediaPhoto, Media: bot.FileRef(fileID)},
    },
})
```

Documents and audio files can only be grouped with their own kind.

## Reply markup

`SendMessageParams.ReplyMarkup` and the media methods take a
`bot.ReplyMarkup`: an `*InlineKeyboardMarkup` or a `*ForceReply`
(nil sends none). Buttons can carry `CallbackData`, `URL`, `WebApp` or
`CopyText`, and a `Style` (`ButtonStylePrimary`, `ButtonStyleSuccess`,
`ButtonStyleDanger`). Editing accepts inline keyboards only:
`EditMessageText` and `EditMessageReplyMarkup` take an
`*InlineKeyboardMarkup`, and an empty one removes the buttons.

## Forum topics

```go
topic, err := api.CreateForumTopic(ctx, &bot.CreateForumTopicParams{ChatID: chatID, Name: "Deploys"})
// post into it with SendMessageParams.MessageThreadID = topic.MessageThreadID
_, err = api.SendMessage(ctx, &bot.SendMessageParams{ChatID: chatID, MessageThreadID: topic.MessageThreadID, Text: "Started"})
if bot.IsTopicGone(err) {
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
