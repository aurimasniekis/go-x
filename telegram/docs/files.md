---
title: Files
weight: 40
summary: "Download files users send with GetFile and Download, size limits, and what a self-hosted Bot API server changes."
---

> **Deprecated:** this module moved to `github.com/aurimasniekis/go-x/telegram/bot`;
> it gets no further updates. `telegram/bot` is not released yet.

Messages carry file IDs (`Document.FileID`, `Voice.FileID`, the largest
`PhotoSize` in `Message.Photo`, ...). Downloading takes two steps:

```go
f, err := bot.GetFile(ctx, msg.Document.FileID)
if err != nil {
    return err // a 400 *Error for files over 20 MB on the public Bot API
}
out, err := os.CreateTemp(dir, "upload-*")
if err != nil {
    return err
}
defer out.Close()
n, err := bot.Download(ctx, f, out)
switch {
case errors.Is(err, telegram.ErrTooLarge):
    // larger than the client's limit; nothing or exactly the limit was written
case err != nil:
    // *Error (non-200 status), *TransportError, or the writer's error
}
_ = n
```

- The download URL contains the token, so `Download` fetches the file
  itself and never returns the URL. Do not build it yourself to hand to a
  browser.
- `File.FilePath` is valid for at least an hour; call `GetFile` again
  when an old one fails with a 404 `*Error`.
- `Download` refuses, with `ErrInvalidRequest`, a path that is not a
  plain relative path (`documents/file_7.pdf`).
- The limit is 20 MiB (`MaxDownloadSize`) unless `WithMaxDownloadSize`
  sets another. A file whose size is known to exceed it is refused before
  the request; otherwise the copy stops at the limit.

## Self-hosted Bot API server

Point the client at a [self-hosted Bot API server](https://github.com/tdlib/telegram-bot-api)
with `WithBaseURL("https://botapi.example.com")` (or a loopback http URL
on the same machine) and raise `WithMaxDownloadSize`: such a server
serves files of up to 2 GB. In its `--local` mode `File.FilePath` is an
absolute path on the server's disk, which `Download` does not fetch; read
the file from that disk instead.
