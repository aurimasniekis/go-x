---
title: Leases and crashes
weight: 20
summary: "How claiming works, how long a lease lasts, and what happens to jobs of a worker that died or stalled."
---

Claiming is one atomic statement that picks the oldest due job of a
registered kind, marks it `running`, counts the attempt and sets
`lease_expires_at` to now plus the kind's `Timeout` plus `WithLeaseGrace`
(default 30s). Two runners over the same table never claim the same job on SQLite, whose single
writer serializes the statement; the statement also re-checks `state = 'queued'`
so other engines do not hand one job out twice, but test that before relying on it.

If a worker dies, its job stays `running` until the lease expires. Then
`Runner.ReleaseOrphanedLeases` queues it again, due now, with
`last_error = "lease expired"`; when its attempts are spent it is failed
instead. `Run` calls it on every poll, so a healthy worker on any process
recovers other workers' jobs. It returns how many jobs it queued and failed, and reports an `EventReleased`
per queued job and an `EventFailed` per failed job. `Run` does this once per
poll, not on every wake-up.

A job that is cut off by shutdown is queued again without counting its attempt,
so a job that always outlives the shutdown grace never uses up its attempts
across restarts.

Every outcome write is guarded by the attempt number the worker was given. If
a worker finishes after its lease was released (and maybe claimed by someone
else), the write changes nothing, an `EventLeaseLost` is reported and the
result is discarded. That is why handlers must be idempotent: a job can run
more than once.

Keep `Timeout` above the longest legitimate run; the lease is not extended
while a handler works.
