// Package telegram is a minimal client for the Telegram Bot API: send and
// edit messages, upload files, answer inline keyboard taps, receive updates by long
// polling or webhook, and download files.
//
// Deprecated: moved to github.com/aurimasniekis/go-x/telegram/bot; this module
// gets no further updates. Existing code keeps compiling against this module,
// but new work should use telegram/bot.
//
// Create a Client with New and a bot token; WithBaseURL points it at a
// self-hosted Bot API server or a test server, WithHTTPClient supplies the
// HTTP client. The typed methods cover what most bots need (GetMe,
// SendMessage, EditMessageText, AnswerCallbackQuery, GetUpdates,
// SetWebhook, DeleteWebhook, GetFile, Download), uploads (SendDocument,
// SendPhoto, SendMediaGroup with UploadFile and FileRef), forum topics,
// pinning, deleting and the bot's command menu; Client.Call reaches any
// other method. A message's ReplyMarkup is an inline keyboard or a
// ForceReply. Webhook handlers check the secret token with
// CheckSecretToken and decode the body into an Update.
//
// # Flood control
//
// The sendqueue subpackage is an outbound queue that keeps a bot inside
// Telegram's rate limits (global and per-chat buckets, priorities,
// coalescing, 429 pauses, blocked chats, bounded memory).
//
// # Testing
//
// The telegramtest subpackage is a fake Bot API server for tests of code that
// uses this package: it enforces Telegram's documented limits, rate limits
// with retry_after, delivers updates and simulates forum topics.
//
// # The token stays out of errors
//
// The bot token is part of every request URL, and net/http prints URLs in
// its errors. No error from this package contains the token, its secret
// part or the webhook secret token: transport errors lose their URL, and
// text from the server or the network stack is redacted. Redirects are
// never followed, so the token cannot be carried to another host, and the
// token and base URL are validated so they cannot add to the URL.
//
// # Errors
//
// A failed call returns one of:
//
//   - *Error: Telegram answered with an error, or with something that is
//     not a Bot API answer. errors.Is matches ErrUnauthorized,
//     ErrForbidden, ErrConflict, ErrRateLimited, ErrNotModified and
//     ErrTopicGone (IsTopicGone).
//   - *TransportError: the request was not sent or its answer not read.
//     errors.Is matches context.Canceled and context.DeadlineExceeded.
//   - ErrInvalidRequest (wrapped): a parameter was refused before sending.
//   - ErrTooLarge (wrapped): a download exceeded the limit.
//
// IsPermanent tells failures that repeating cannot fix from temporary
// ones, and RetryAfter returns the delay Telegram asks for when it rate
// limits the bot.
//
// # Concurrency
//
// A Client is immutable after New and safe for concurrent use by multiple
// goroutines. Its zero value is not usable.
package telegram
