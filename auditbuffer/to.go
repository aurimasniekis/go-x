package auditbuffer

import (
	"context"
	"errors"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/auditchain"
	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/outbox"
)

// To delivers to another sink in this process, such as an auditchain.Store.
// An error wrapping [auditchain.ErrDuplicate] means the sink has the event
// already and counts as delivered. An error wrapping [audit.ErrInvalidEvent]
// or [auditchain.ErrReservedAction], and one marked with
// [backoff.Permanent], refuses the event for good; so does a payload that is
// not an event. Every other error is retried, until it succeeds or the event
// is given up with [Buffer.GiveUp]. To returns nil for a nil s, which [New]
// refuses.
//
// Counting a duplicate as delivered trusts that the sink's event with that ID
// is this one. auditchain up to 0.10 compares IDs only, so another event
// written under the ID of a delivered one is dropped there and reported as
// delivered here: never take IDs from untrusted input. A later auditchain
// answers such an event with an error of its own, which To retries like any
// other, so it holds back the events behind it until given up.
func To(s audit.Sink) outbox.Publisher {
	if s == nil {
		return nil
	}
	return sinkPublisher{s}
}

type sinkPublisher struct{ sink audit.Sink }

// Publish writes the event of m to the sink.
func (p sinkPublisher) Publish(ctx context.Context, m outbox.Message) error {
	var e audit.Event
	if err := decode(m.Payload, &e); err != nil {
		return backoff.Permanent(err)
	}
	err := p.sink.Write(ctx, e)
	switch {
	// The refusals come first: one may wrap auditchain.ErrDuplicate too.
	case errors.Is(err, audit.ErrInvalidEvent),
		errors.Is(err, auditchain.ErrReservedAction):
		return backoff.Permanent(err)
	case err == nil, errors.Is(err, auditchain.ErrDuplicate):
		return nil
	}
	return err
}
