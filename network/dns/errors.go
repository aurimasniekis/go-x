package dns

import "errors"

var (
	// ErrNoHandler is returned by [NewServer] for a nil handler and by the
	// serving methods of the zero [Server].
	ErrNoHandler = errors.New("dns: no handler")
	// ErrInvalidOption is returned by [NewServer] and [NewForwarder] for an
	// option value out of range, and by NewForwarder for an unusable resolver
	// address or more than eight of them.
	ErrInvalidOption = errors.New("dns: invalid option")
	// ErrInvalidName is returned by [CheckZone] for a name that a [Zone] cannot
	// hold, and wrapped by the lookups of a [Forwarder] for a name that cannot
	// be asked.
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
	// ErrNoResolver is returned by [NewForwarder] for an empty list of
	// resolvers and by the lookups of the zero [Forwarder].
	ErrNoResolver = errors.New("dns: no resolver")
	// ErrNotFound is wrapped by [Forwarder.LookupNetIP] for a name that does not
	// exist or has no address of the asked family.
	ErrNotFound = errors.New("dns: no such host")
	// ErrUpstream is wrapped by the lookups of a [Forwarder] when no resolver
	// gave a usable answer, or its clock or random source failed.
	ErrUpstream = errors.New("dns: lookup failed")
	// ErrBusy is wrapped by the lookups of a [Forwarder] when too many are
	// under way.
	ErrBusy = errors.New("dns: too many lookups")
)

// errBadResponse says what a resolver sent cannot be used.
var errBadResponse = errors.New("dns: unusable response")
