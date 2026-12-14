---
title: Copy and migrate
weight: 30
summary: "Copy one object or migrate a prefix between any two stores: verification, spooling, dry runs, removing the source and the error when the source cannot list."
---

`Copy` and `Migrate` move data between any two `Store` implementations, for
example from `Local` to `S3` when a deployment outgrows its disk.

## One object

```go
err := objstore.Copy(ctx, dst, src, "reports/q3.pdf")
```

The destination always receives the object's SHA-256, so damage in transit is
refused with `ErrChecksum` and leaves the destination untouched:

- A key that is content addressed (its last segment is a SHA-256, as in `CAS`)
  is streamed straight through, verified against its address.
- Any other key is first spooled to a temporary file to learn its SHA-256
  (`WithTempDir` sets the directory, `os.TempDir` is the default).

## Many objects

```go
report, err := objstore.Migrate(ctx, dst, src, "attachments/",
    objstore.WithProgress(func(key string, copied bool) { log.Println(key, copied) }))
fmt.Println(report.Copied, report.Present, report.Bytes)
```

`Migrate` lists `src` below the prefix and copies each object the destination
lacks or holds with another size. It is idempotent: if it is interrupted, run it
again. The source must implement `Lister`; otherwise the error wraps
`errors.ErrUnsupported`. Using the same store as both ends is `ErrInvalidOption`.

- `WithDryRun(true)` counts without copying or deleting.
- `WithRemoveSource(true)` deletes each source object once it is in the
  destination with the same size, which turns the copy into a move.

Moving a live store: run `Migrate`, switch writers to the destination, run it
again to catch what was written meanwhile, and only then remove the source
(with `WithRemoveSource`) or the old data.
