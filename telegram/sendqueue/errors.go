package sendqueue

import "errors"

// Errors returned by [Queue.Enqueue] or passed to [Message.Done]. Match them
// with errors.Is; a wrapped Telegram answer is still reachable with
// errors.As.
var (
	// ErrBlocked means the chat blocked the bot or the bot cannot write to
	// it. [Queue.Enqueue] returns it for a chat marked blocked, and Done
	// receives it (wrapping Telegram's answer) for the message that got the
	// 403 and for every message dropped with it.
	ErrBlocked = errors.New("sendqueue: chat blocked the bot")
	// ErrQueueFull means a queue bound was reached. Enqueue returns it when
	// the new message is the least urgent one; Done receives it for a queued
	// message that was dropped to make room.
	ErrQueueFull = errors.New("sendqueue: queue full")
	// ErrCoalesced is passed to Done of a queued message that a newer one
	// with the same chat and key replaced.
	ErrCoalesced = errors.New("sendqueue: replaced by a newer message")
	// ErrClosed means the queue stopped. Enqueue returns it after Run
	// ended, and Done receives it (wrapping the cause when a call was cut
	// off) for messages dropped at shutdown.
	ErrClosed = errors.New("sendqueue: closed")
	// ErrInvalidOption is wrapped by errors from [New], [Limits.Validate]
	// and [Queue.SetLimits] for a value that is out of range.
	ErrInvalidOption = errors.New("sendqueue: invalid option")
	// ErrInvalidMessage is returned by [Queue.Enqueue] for a message without
	// a Send function or with an invalid Priority (Done is not called), and
	// by [Take] when called outside a SendFunc.
	ErrInvalidMessage = errors.New("sendqueue: invalid message")
	// ErrRunning is returned by a second call of [Queue.Run]: a queue runs
	// once.
	ErrRunning = errors.New("sendqueue: already started")
)
