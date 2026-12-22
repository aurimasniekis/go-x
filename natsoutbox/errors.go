package natsoutbox

import (
	"errors"
	"fmt"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/aurimasniekis/go-x/backoff"
)

var (
	// ErrInvalidOption is returned, wrapped, by the constructors and
	// [EventSubject] for a nil dependency or an option out of range.
	ErrInvalidOption = errors.New("natsoutbox: invalid option")
	// ErrInvalidSubject is returned, wrapped, by [ValidateSubject], by the
	// function [EventSubject] makes and by [Publisher.Publish] for a subject
	// that cannot be published to. It is permanent.
	ErrInvalidSubject = errors.New("natsoutbox: invalid subject")
	// ErrInvalidMessage is returned, wrapped, by [Publisher.Publish] for a
	// message without an ID, or with a header name or value that NATS cannot
	// carry unchanged. It is permanent.
	ErrInvalidMessage = errors.New("natsoutbox: invalid message")
	// ErrPayloadTooLarge is returned, wrapped, by [Publisher.Publish] when
	// headers and payload exceed the server's max_payload or the stream's
	// max_msg_size. It is permanent.
	ErrPayloadTooLarge = errors.New("natsoutbox: payload too large")
	// ErrAckTimeout is returned, wrapped, by [Publisher.Publish] when no
	// acknowledgement arrived within the ack wait. The message may have been
	// stored; publishing it again is safe because of its Nats-Msg-Id. It is
	// temporary.
	ErrAckTimeout = errors.New("natsoutbox: no publish acknowledgement in time")
	// ErrUnexpectedAck is returned, wrapped, by [Publisher.Publish] when the
	// acknowledgement is empty or comes from another stream than
	// [WithStream] names. It is temporary: it points at the configuration of
	// the application or the server, not at the message.
	ErrUnexpectedAck = errors.New("natsoutbox: unexpected publish acknowledgement")
)

// errCodeMessageTooLarge is the JetStream API error code for a message above
// the stream's max_msg_size.
const errCodeMessageTooLarge jetstream.ErrorCode = 10054

// IsPermanent reports whether publishing the same message again cannot
// succeed without changing the message or the limits it broke: the error is
// [ErrInvalidSubject], [ErrInvalidMessage] or [ErrPayloadTooLarge], the NATS
// equivalent of one of them, or marked with backoff.Permanent. Every other
// error, including unknown ones, is temporary, so that nothing is given up on
// by mistake. IsPermanent(nil) is false.
func IsPermanent(err error) bool {
	return backoff.IsPermanent(err) ||
		errors.Is(err, ErrInvalidSubject) ||
		errors.Is(err, ErrInvalidMessage) ||
		tooLarge(err) ||
		errors.Is(err, nats.ErrBadSubject)
}

func tooLarge(err error) bool {
	if errors.Is(err, ErrPayloadTooLarge) || errors.Is(err, nats.ErrMaxPayload) {
		return true
	}
	api, ok := errors.AsType[*jetstream.APIError](err)
	return ok && api.ErrorCode == errCodeMessageTooLarge
}

// classify wraps an error of a publish to subject: it names the cause with a
// sentinel where there is one and marks permanent errors.
func classify(subject string, err error) error {
	if tooLarge(err) && !errors.Is(err, ErrPayloadTooLarge) {
		err = fmt.Errorf("%w: %w", ErrPayloadTooLarge, err)
	}
	err = fmt.Errorf("natsoutbox: publish to %q: %w", subject, err)
	if IsPermanent(err) {
		return backoff.Permanent(err)
	}
	return err
}
