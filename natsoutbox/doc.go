// Package natsoutbox publishes the messages of a transactional outbox to
// NATS JetStream: a [Publisher] is an [outbox.Publisher].
//
// # Entry points
//
// [Connect] dials a server and owns the connection, [NewFromConn] publishes
// over a connection the application manages, and [New] takes any
// [JetStream] (a jetstream.JetStream, or the fake of package
// natsoutboxtest). Hand the publisher to outbox.NewRelay.
//
// # What a publish does
//
// The subject comes from a [SubjectFunc] ([WithSubject]; by default the
// message's own Subject, and [EventSubject] builds
// evt.<app>.<type>.<subject tokens>). It is checked with [ValidateSubject].
// The message's headers are copied, the Nats-Msg-Id header is set to the
// message ID, so the stream drops a republish inside its duplicate window,
// and the call returns only after the stream acknowledged the message within
// the ack wait ([WithAckWait], default [DefaultAckWait]). A duplicate
// acknowledgement is a success. Publishing creates no streams: the
// application or its operator does.
//
// # Errors
//
// [IsPermanent] separates failures that publishing the same message again
// cannot fix (an invalid subject or header, a payload above the limit) from
// temporary ones (ack timeout, no stream, no responders, connection loss,
// authorization). Permanent errors are also marked with backoff.Permanent.
// The relay of the outbox module dead-letters a message at once when its error
// is permanent, and retries every other error with backoff until its attempt or
// age limit.
//
// # Zero values and concurrency
//
// The zero Publisher is not usable; make one with [Connect], [NewFromConn]
// or [New]. A Publisher is safe for concurrent use. A [SubjectFunc] and an
// ack hook must be safe for concurrent use if the publisher is used
// concurrently.
package natsoutbox
