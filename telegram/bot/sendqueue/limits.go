package sendqueue

import (
	"errors"
	"fmt"
	"math"
)

// Upper bounds for [Limits]. The rates stay at or below Telegram's published
// limits (about 30 messages a second overall, about one a second per chat
// with short bursts, 20 a minute per group); the queue bounds keep memory
// bounded.
const (
	// MaxGlobalPerSecond is the largest Limits.GlobalPerSecond.
	MaxGlobalPerSecond = 30
	// MaxChatPerSecond is the largest Limits.ChatPerSecond.
	MaxChatPerSecond = 1
	// MaxChatBurst is the largest Limits.ChatBurst.
	MaxChatBurst = 3
	// MaxGroupPerMinute is the largest Limits.GroupPerMinute.
	MaxGroupPerMinute = 20
	// MaxQueueTotal is the largest Limits.QueueTotal.
	MaxQueueTotal = 50000
	// MaxQueuePerChat is the largest Limits.QueuePerChat.
	MaxQueuePerChat = 1000
)

var errOutOfRange = errors.New("out of range")

var errPerChatAboveTotal = errors.New("QueuePerChat must not exceed QueueTotal")

// Limits are the queue's rate limits and bounds. The zero value passed to
// [WithLimits] or [Queue.SetLimits] is invalid; start from [DefaultLimits].
// Limits is a plain value.
type Limits struct {
	// GlobalPerSecond bounds all sends together; it is also the global
	// burst. At most [MaxGlobalPerSecond]; the default is 25, a margin below
	// Telegram's 30.
	GlobalPerSecond float64
	// ChatPerSecond bounds sends to one private chat. At most
	// [MaxChatPerSecond]; the default is 1.
	ChatPerSecond float64
	// ChatBurst is how many sends to one private chat may go back to back.
	// Between 1 and [MaxChatBurst]; the default is 3.
	ChatBurst int
	// GroupPerMinute bounds sends to one group, supergroup or channel; it is
	// also the group burst. Between 1 and [MaxGroupPerMinute]; the default is
	// 20.
	GroupPerMinute int
	// QueueTotal bounds the messages waiting over every chat. Between 1 and
	// [MaxQueueTotal]; the default is 5000.
	QueueTotal int
	// QueuePerChat bounds the messages waiting for one chat. Between 1 and
	// [MaxQueuePerChat] and at most QueueTotal; the default is 50.
	QueuePerChat int
}

// DefaultLimits returns the defaults documented on each [Limits] field.
func DefaultLimits() Limits {
	return Limits{
		GlobalPerSecond: 25,
		ChatPerSecond:   1,
		ChatBurst:       3,
		GroupPerMinute:  20,
		QueueTotal:      5000,
		QueuePerChat:    50,
	}
}

// Validate reports every limit outside its bounds. The error wraps
// [ErrInvalidOption].
func (l Limits) Validate() error {
	var errs []error

	rate := func(name string, v, hi float64) {
		if math.IsNaN(v) || v <= 0 || v > hi {
			errs = append(errs, fmt.Errorf("%w: %s must be above 0 and at most %g, got %g", errOutOfRange, name, hi, v))
		}
	}
	count := func(name string, v, hi int) {
		if v < 1 || v > hi {
			errs = append(errs, fmt.Errorf("%w: %s must be between 1 and %d, got %d", errOutOfRange, name, hi, v))
		}
	}

	rate("GlobalPerSecond", l.GlobalPerSecond, MaxGlobalPerSecond)
	rate("ChatPerSecond", l.ChatPerSecond, MaxChatPerSecond)
	count("ChatBurst", l.ChatBurst, MaxChatBurst)
	count("GroupPerMinute", l.GroupPerMinute, MaxGroupPerMinute)
	count("QueueTotal", l.QueueTotal, MaxQueueTotal)
	count("QueuePerChat", l.QueuePerChat, MaxQueuePerChat)

	if l.QueuePerChat > l.QueueTotal {
		errs = append(errs, errPerChatAboveTotal)
	}

	if len(errs) == 0 {
		return nil
	}

	return fmt.Errorf("%w: limits: %w", ErrInvalidOption, errors.Join(errs...))
}
