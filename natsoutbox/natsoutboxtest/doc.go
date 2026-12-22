// Package natsoutboxtest tests code that publishes through natsoutbox without
// a NATS server.
//
// [JetStream] is an in-memory natsoutbox.JetStream: pass it to
// natsoutbox.New. It records what was published, drops duplicates by
// Nats-Msg-Id like a stream does, and fails on demand ([JetStream.FailNext],
// [JetStream.SetError], [JetStream.LoseAcks], [JetStream.Stall]). It has no
// duplicate window, stream limits or subject filters. It is safe for
// concurrent use; the zero value is ready.
//
// [Run] is the conformance suite for a natsoutbox.JetStream: it holds the
// fake and a real server to the same behavior.
package natsoutboxtest
