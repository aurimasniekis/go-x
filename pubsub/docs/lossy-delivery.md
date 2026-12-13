---
title: Lossy delivery
weight: 10
summary: How drops work, how to size queues and how to pair the bus with a durable source.
---

`Publish` never blocks. Each subscriber has a queue of the size passed to
`Subscribe`; when it is full the new event is discarded and
`Sub.Dropped()` grows. Use `WithObserver` to export drop counts as
metrics.

Treat the bus as a latency optimisation: keep the real state in a store and
publish a "something changed" event. A subscriber that sees `Dropped() > 0`
(or reconnects) re-reads the store.

```go
bus := pubsub.New[string]()
sub := bus.Subscribe(16, "jobs")
defer sub.Close()
for range sub.C() {
    // reload from the store
}
```

Always `Close` a subscription you no longer read: its channel is then closed
and the bus stops delivering to it. `Close` may be called repeatedly.
