package dns

import "errors"

var (
	// ErrNoHandler is returned by [NewServer] for a nil handler and by the
	// serving methods of the zero [Server].
	ErrNoHandler = errors.New("dns: no handler")
	// ErrInvalidOption is returned by [NewServer] for an option value out of
	// range.
	ErrInvalidOption = errors.New("dns: invalid option")
	// ErrInvalidName is returned by [CheckZone] for a name that a [Zone] cannot
	// hold.
	ErrInvalidName = errors.New("dns: invalid name")
	// ErrNoArrivalAddress is returned by the [Arrival] handler when the address
	// the query arrived at is unknown or unspecified.
	ErrNoArrivalAddress = errors.New("dns: arrival address unknown")
	// ErrHandlerFailed is in [Event.Err] when the handler panicked, ended its
	// goroutine or returned an unknown [Kind].
	ErrHandlerFailed = errors.New("dns: handler failed")
	// ErrAnswerTooLarge is in [Event.Err] when an answer does not fit into a
	// DNS message of 65535 bytes.
	ErrAnswerTooLarge = errors.New("dns: answer too large")
)
