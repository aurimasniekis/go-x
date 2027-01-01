package auditbuffer

import "errors"

// Errors returned, wrapped, by this package; test with errors.Is.
var (
	// ErrInvalidOption is returned by [New] for a nil database or
	// destination and for an option value out of range.
	ErrInvalidOption = errors.New("auditbuffer: invalid option")
	// ErrNotDurable is returned by [New] for a database whose writer does
	// not run with synchronous FULL or EXTRA, and so could lose events it
	// had reported as stored.
	ErrNotDurable = errors.New("auditbuffer: database does not sync every commit")
	// ErrFull is returned by [Buffer.Write] when the event does not fit in
	// the limits that apply to it. The event is not stored.
	ErrFull = errors.New("auditbuffer: buffer is full")
	// ErrNotStored is returned by [Buffer.Write] when the event could not be
	// encoded or the database did not commit it. It also wraps the cause.
	ErrNotStored = errors.New("auditbuffer: event not stored")
	// ErrDuplicate is returned by [Buffer.Write] when the buffer already
	// holds a different event with the same ID. The new one is not stored.
	ErrDuplicate = errors.New("auditbuffer: another event with this ID is stored")
	// ErrNotDelivered is returned by [Buffer.Write] at level [Delivered]
	// when the event IS stored but the destination did not accept it in
	// time. It stays in the buffer.
	ErrNotDelivered = errors.New("auditbuffer: event stored but not delivered")
	// ErrRefused is returned, together with [ErrNotDelivered], when the
	// destination refused the event for good. It is kept as dead; see
	// [Buffer.Requeue].
	ErrRefused = errors.New("auditbuffer: destination refused the event")
)
