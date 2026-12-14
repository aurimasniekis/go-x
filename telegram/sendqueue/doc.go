// Package sendqueue is a flood-control-aware outbound queue for a Telegram
// bot. Every message the bot sends, edits or deletes goes through one
// [Queue], which keeps the bot inside Telegram's rate limits and keeps its
// own memory bounded.
//
// Create a Queue with [New] and a [telegram.Client], start it with
// [Queue.Run] in a goroutine, and hand it work with [Queue.Enqueue]: a
// [Message] holds the chat, a [Priority], an optional coalescing Key, the
// [SendFunc] that makes the call and an optional Done callback.
//
// # What it does
//
//   - Token buckets: a global bucket (default 25 a second, a margin below
//     Telegram's 30), one per private chat (1 a second, burst 3) and one per
//     group (20 a minute). Edits, deletes and media count as sends. A message
//     without a chat (ChatID 0, such as a callback answer) takes only a
//     global token. [Limits] and [Queue.SetLimits] change them.
//   - Priorities: the queue always sends the most urgent message among the
//     chats whose buckets allow a send, oldest first within a class. A share
//     of the workers is kept for [Interactive] messages.
//   - Order: one call per chat is in flight at a time, so a chat's messages
//     keep their order within a class.
//   - Coalescing: a message with the same ChatID and Key as one still queued
//     replaces it, taking its place in the queue when the class is the same;
//     the replaced message's Done gets [ErrCoalesced]. A message already in
//     flight is never replaced; the newer one is queued after it.
//   - Bounds: Limits.QueueTotal messages over every chat and
//     Limits.QueuePerChat per chat. When a bound is reached the least urgent
//     queued message (the oldest of its class) is dropped for a more urgent
//     newcomer, and a newcomer that is less urgent than everything queued is
//     refused with [ErrQueueFull]. The chat that lost a message gets one
//     overflow notice ("N updates - open the app", see [WithOverflow]), which
//     is bounded separately: at most one per chat, and at most
//     [Limits].QueueTotal notices in all; a refused Enqueue gets none.
//   - 429: retry_after pauses the chat, or every chat when the answer is
//     global (a call without a chat, or a second chat got a 429 within a
//     second; Telegram does not say which limit it was); a global pause is
//     capped at [MaxGlobalPause]. A message is retried
//     at most [MaxRetries] times, whatever the reason; 5xx answers and
//     transport failures back off 1, 2 and 4 seconds.
//   - 403: the chat is marked blocked, its queue is dropped ([ErrBlocked])
//     and [WithOnBlocked] is called once. Enqueue refuses the chat until
//     [Queue.SetBlocked] clears it.
//
// # Several calls in one message
//
// A SendFunc that makes more than one Bot API call, such as an album plus a
// follow-up, calls [Take] before each call after the first. Take waits for a
// token of the chat and the global bucket, so the extra calls obey the same
// limits.
//
// # Callbacks and observing
//
// Done, OnBlocked, the overflow builder and the observer are never called
// while the queue's lock is held, so they may call back into the queue.
// [WithObserver] receives an [Event] per outcome for metrics; the queue
// itself imports no metrics package and logs only through [WithLogger].
//
// # Time
//
// All waiting uses the [clock.Clock] given to [WithClock], so a test with a
// [clock.Fake] and the telegramtest server runs without sleeping.
//
// # Concurrency
//
// A Queue is safe for concurrent use by multiple goroutines. It runs once:
// see [Queue.Run] for what a second call and shutdown do.
package sendqueue
