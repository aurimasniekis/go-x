// Package sse writes Server-Sent Events (text/event-stream) from net/http
// handlers and keeps long-lived streams healthy.
//
// # Writing a stream
//
// [NewWriter] sets the streaming headers (Content-Type, Cache-Control and
// X-Accel-Buffering so reverse proxies do not buffer), sends the status line
// and flushes. It uses [http.ResponseController], so wrapped response writers
// that implement Unwrap work; if flushing is unsupported it returns
// [ErrNoFlush]; the headers and the 200 status are already written by then, so
// the caller can no longer send a different status. [Writer.Event] sends one framed
// event with an optional name and id; string and []byte data are sent
// verbatim, anything else as JSON. Multi-line data is split into one data
// line per line. [Writer.Comment], [Writer.Retry] and [Writer.Heartbeat]
// cover comments, the reconnection delay and idle keep-alives.
//
// # Resuming
//
// [LastEventID] reads the id a reconnecting client wants to resume after,
// from the Last-Event-ID header or the lastEventId query parameter.
//
// # Guarding a stream
//
// A [Guard] re-checks authorization when a signal arrives and on a timer,
// and ends the stream with a final "end" event naming the reason when the
// check fails. Run it next to the code that sends events.
//
// # Time and concurrency
//
// Heartbeat and Guard timers use a [clock.Clock]; [WithClock] injects a fake
// one in tests. A [Writer] is safe for concurrent use: every frame is
// written and flushed under one lock, so a heartbeat goroutine can run next
// to the event loop. A Guard has no mutable state of its own and may be
// reused; the zero Guard (no Check) only waits for the context.
package sse
