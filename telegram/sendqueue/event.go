package sendqueue

import (
	"fmt"
	"time"
)

// Priority is a message's class. A lower value is more urgent: the queue
// always sends the most urgent message among the chats whose buckets allow a
// send, and when a bound is reached it drops the least urgent one first.
//
// Priority is strict: within a chat a more urgent message always goes first,
// and across chats a more urgent message wins whenever the global bucket is
// the bottleneck. Under sustained more urgent load, [Low] and [Bulk] messages
// can wait indefinitely.
type Priority uint8

// Priority classes, most urgent first.
const (
	// Interactive is a reply to the user's own action, such as a callback
	// answer. A share of the workers is kept for it.
	Interactive Priority = iota + 1
	// Urgent is a message the user must see soon, such as a prompt that
	// waits for an answer.
	Urgent
	// Normal is an ordinary message. Overflow notices use it.
	Normal
	// Low is an edit of an earlier message or another refresh.
	Low
	// Bulk is a digest or other background traffic.
	Bulk
)

const numClasses = int(Bulk)

func (p Priority) valid() bool { return p >= Interactive && p <= Bulk }

func (p Priority) idx() int { return int(p) - 1 }

// String returns the class name, or "Priority(n)" for an invalid value.
func (p Priority) String() string {
	switch p {
	case Interactive:
		return "interactive"
	case Urgent:
		return "urgent"
	case Normal:
		return "normal"
	case Low:
		return "low"
	case Bulk:
		return "bulk"
	}

	return fmt.Sprintf("Priority(%d)", uint8(p))
}

// EventKind says what an [Event] reports.
type EventKind uint8

// Event kinds.
const (
	// EventSent: a message was accepted by Telegram.
	EventSent EventKind = iota + 1
	// EventFailed: a message failed for good (a permanent error or no
	// retries left).
	EventFailed
	// EventBlocked: a send got 403 and the chat was marked blocked.
	EventBlocked
	// EventCoalesced: a queued message was replaced by a newer one.
	EventCoalesced
	// EventDroppedFull: a message was dropped because a queue bound was
	// reached.
	EventDroppedFull
	// EventDroppedBlocked: a queued message was dropped because its chat
	// was marked blocked.
	EventDroppedBlocked
	// EventDroppedShutdown: a message was dropped because the queue
	// stopped.
	EventDroppedShutdown
	// EventRateLimited: Telegram answered 429. Wait is the pause and Global
	// says whether it covers every chat.
	EventRateLimited
	// EventOverflowNotice: a chat got an overflow notice queued.
	EventOverflowNotice
	// EventQueueWait: a message was dispatched for the first time. Wait is
	// how long it waited in the queue.
	EventQueueWait
)

// String returns the kind's name, or "EventKind(n)" for an unknown value.
func (k EventKind) String() string {
	switch k {
	case EventSent:
		return "sent"
	case EventFailed:
		return "failed"
	case EventBlocked:
		return "blocked"
	case EventCoalesced:
		return "coalesced"
	case EventDroppedFull:
		return "dropped_full"
	case EventDroppedBlocked:
		return "dropped_blocked"
	case EventDroppedShutdown:
		return "dropped_shutdown"
	case EventRateLimited:
		return "rate_limited"
	case EventOverflowNotice:
		return "overflow_notice"
	case EventQueueWait:
		return "queue_wait"
	}

	return fmt.Sprintf("EventKind(%d)", uint8(k))
}

// Event is one observation passed to the function given to [WithObserver]:
// feed it into metrics or logs. Which fields are set depends on Kind.
type Event struct {
	// Kind says what happened.
	Kind EventKind
	// Priority is the class of the message concerned.
	Priority Priority
	// ChatID is the chat of the message; 0 for a call without a chat.
	ChatID int64
	// Wait is the pause of an EventRateLimited or the queue time of an
	// EventQueueWait; zero otherwise.
	Wait time.Duration
	// Global is set on an EventRateLimited that paused every chat.
	Global bool
}
