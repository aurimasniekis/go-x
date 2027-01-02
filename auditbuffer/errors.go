package auditbuffer

import "errors"

// Errors returned, wrapped, by this package; test with errors.Is.
var (
	// ErrInvalidOption is returned by [New] for a nil database or
	// destination, an option value out of range or a table of another use,
	// and by [Buffer.GiveUp] and [Buffer.Discard] for an empty reason.
	ErrInvalidOption = errors.New("auditbuffer: invalid option")
	// ErrNotDurable is returned by [New], and by [Buffer.Write] together
	// with [ErrNotStored], for a database whose writer does not run with
	// synchronous FULL or EXTRA, and so could lose events it had reported as
	// stored.
	ErrNotDurable = errors.New("auditbuffer: database does not sync every commit")
	// ErrFull is returned by [Buffer.Write] when the event does not fit in
	// the limits that apply to it. The event is not stored.
	ErrFull = errors.New("auditbuffer: buffer is full")
	// ErrNotStored is returned by [Buffer.Write] when the event was refused
	// or the database did not commit it. It also wraps the cause. When the
	// commit did not return (a panic or runtime.Goexit in it) the outcome is
	// unknown, and the event may be stored.
	ErrNotStored = errors.New("auditbuffer: event not stored")
	// ErrTooLarge is returned by [Buffer.Write], together with
	// [ErrNotStored], for an event over the limit of [WithMaxEventBytes].
	ErrTooLarge = errors.New("auditbuffer: event too large")
	// ErrDuplicate is returned by [Buffer.Write] when the buffer already
	// holds a different event with the same ID. The new one is not stored, and
	// counts in [Status.Lost].
	ErrDuplicate = errors.New("auditbuffer: another event with this ID is stored")
	// ErrNotDelivered is returned by [Buffer.Write] at level [Delivered]
	// when the event IS stored but the destination did not accept it in
	// time, and by [Buffer.Flush] when events are still pending because a
	// delivery failed or its context ended. They stay in the buffer.
	ErrNotDelivered = errors.New("auditbuffer: event stored but not delivered")
	// ErrRefused is returned, together with [ErrNotDelivered], when the
	// destination refused the event for good, or when the event is written
	// again after it was refused or given up. It is kept as dead; see
	// [Buffer.Requeue].
	ErrRefused = errors.New("auditbuffer: destination refused the event")
	// ErrNotDead is returned by [Buffer.Discard] when no dead event has the
	// ID.
	ErrNotDead = errors.New("auditbuffer: no dead event has this ID")
)
