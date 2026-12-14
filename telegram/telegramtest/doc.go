// Package telegramtest is a fake Telegram Bot API server for tests of code
// that uses the telegram package, or any Bot API client: no network, no real
// bot, no token.
//
// New starts an httptest server that serves /bot<token>/<method> and
// /file/bot<token>/<path>. Point a client at it:
//
//	srv := telegramtest.New(t)
//	c, _ := telegram.New(srv.Token(), telegram.WithBaseURL(srv.URL()))
//
// Parameters may arrive as a query string, a URL-encoded form, JSON or
// multipart/form-data. The fake serves getMe, getChat, leaveChat,
// sendMessage, editMessageText, editMessageReplyMarkup, deleteMessage,
// deleteMessages, pinChatMessage, unpinChatMessage, answerCallbackQuery,
// sendDocument, sendPhoto, sendMediaGroup, getFile, getUpdates, setWebhook,
// deleteWebhook, getWebhookInfo, createForumTopic, editForumTopic,
// setMyCommands and setChatMenuButton. Any other method answers 404.
//
// # What it enforces
//
// The limits are the documented ones, so a client that ignores them fails
// its tests: message text 1-4096 and captions up to 1024 UTF-16 code units,
// entities inside the text, callback data 1-64 bytes, exactly one action
// per inline button, web_app buttons only in private chats, albums of 2-10
// items (documents only with documents), getFile up to 20 MB, uploads up to
// 50 MB (photos 10 MB), callback answers up to 200 units, and messages
// older than 48 hours cannot be deleted. Text is counted as sent: the fake
// does not parse parse_mode markup.
//
// # Rate limits
//
// Sends are limited by token buckets that read the clock given to
// WithClock: about one message per second per private chat with a burst of
// three, 20 per minute per group, and 30 per second overall (see Limits). A
// send over a limit answers 429 with parameters.retry_after, so a client's
// retry logic can be tested without sleeping: advance the fake clock. A
// media group counts as one send.
//
// # Updates
//
// PushUpdate queues an update for getUpdates, which long-polls and drops
// what the offset confirms. Deliver posts an update to a webhook, to
// WithWebhookTarget or to the URL registered with setWebhook, with the
// registered secret token in the telegram.SecretTokenHeader header.
// getUpdates answers 409 while a webhook is set, as Telegram does.
//
// # Failures and inspection
//
// FailNext makes the next call of a method fail with a code, description
// and retry_after of your choice; Block makes a chat refuse the bot with
// 403; DisableTopics and GoneTopics simulate forum topics that cannot be
// created or have vanished; CloseTopic and DeleteTopic change one topic.
// Calls records every request, accepted or refused, Messages returns what
// the bot sent and AddFile stores a file a user sent.
//
// # Concurrency
//
// A Server is safe for concurrent use by multiple goroutines. Its zero
// value is not usable: create it with New.
//
// The fake is written from the Bot API documentation, not from observation
// of the real service: passing against it is simulated evidence only. Error
// descriptions follow Telegram's where they are known, but callers should
// branch on codes and the telegram package's errors.Is matches, not text.
package telegramtest
