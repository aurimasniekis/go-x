// Package pubsub is an in-process publish/subscribe bus with bounded
// subscriber queues.
//
// Publishing never blocks: [Bus.Publish] offers each event to every matching
// subscriber with a non-blocking send, and a subscriber whose queue is full
// loses the event, which is counted in [Sub.Dropped]. The bus only lowers
// latency; it is never a durable mechanism, so anything that must not be
// lost needs its own store and the bus merely says "look again".
//
// Create a bus with [New], attach readers with [Bus.Subscribe] (no topics
// means every topic), publish with [Bus.Publish], read from [Sub.C] and
// release with [Sub.Close].
//
// The zero Bus is ready to use. Bus and Sub are safe for concurrent use by
// multiple goroutines. The channel returned by [Sub.C] is closed by
// [Sub.Close].
package pubsub
