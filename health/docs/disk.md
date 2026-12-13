---
title: Disk and directory checks
weight: 30
summary: Check that a data directory takes writes and that its filesystem keeps a free-space reserve, and read filesystem capacity for metrics.
---

Services that write files (databases, recordings, uploads, queues) fail
in confusing ways when the disk fills up or a volume is mounted
read-only. Two built-in checks catch both before requests do.

## DirWritable

```go
checker.MustAdd(health.DirWritable("data.writable", "/var/lib/app"))
```

Each run creates a hidden temporary file in the directory, writes and
syncs it, closes it and removes it. The check is **required**: a failure
fails readiness with code `not_writable`. A full filesystem (`ENOSPC`)
is reported as `disk_full` and only degrades readiness, since reads may
still work.

## DiskSpace

```go
// Keep at least 1 GiB and 5% of the filesystem free.
checker.MustAdd(health.DiskSpace("data.disk", "/var/lib/app", 1<<30, 5))
```

The reserve is the larger of the byte count and the percentage of the
filesystem, so it is breached when available space falls below either.
The check is **optional**: it degrades readiness with code `disk_low`
and a detail wrapping `ErrBelowReserve`, such as
`free space below reserve: 734003200 bytes available, reserve 1073741824 bytes`.
Make it fail readiness instead by setting `Required` on the returned
check:

```go
chk := health.DiskSpace("data.disk", dir, 1<<30, 0)
chk.Required = true
checker.MustAdd(chk)
```

Available space is what an unprivileged process can use (`Avail`),
not including blocks the filesystem reserves for root. When the
filesystem cannot be queried the check degrades with `disk_stat`.

## Custom codes

Pass `WithCode(default, code)` to report your own code instead of a
built-in one, for example to keep a code your dashboards already use.
It works on `DiskSpace` (`disk_low`, `disk_stat`) and `DirWritable`
(`not_writable`, `disk_full`); an invalid code is ignored, and without
the option the codes stay as above.

```go
checker.MustAdd(health.DiskSpace("data.disk", dir, 1<<30, 5,
    health.WithCode(health.CodeDiskLow, "disk_reserve")))
```

## Capacity for metrics

`StatDisk` returns the filesystem's `Total`, `Free` and `Avail`
bytes; `UsedPercent`, `Reserve` and `BelowReserve` do the arithmetic.
Export the numbers as gauges and alert on usage there; keep the readiness
reserve as the last line of defense.

```go
u, err := health.StatDisk(dir)
if err == nil {
    diskAvail.Set(float64(u.Avail))
    diskUsed.Set(u.UsedPercent())
}
```

## Platforms

`StatDisk` works on Linux and macOS. Elsewhere it returns
`ErrUnsupported`, and `DiskSpace` then passes without checking anything,
so it never degrades readiness for a platform it cannot measure.
Check for `ErrUnsupported` yourself if you need to know. `DirWritable` works on every platform, including Plan 9.
