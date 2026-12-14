---
title: Content-addressed storage
weight: 20
summary: "Store blobs by SHA-256 with CAS: deduplicated writes, verified reads, the refresh age, garbage collection of unreferenced blobs and the Verified wrapper."
---

`CAS` stores each distinct content once, under `sha256/<aa>/<sha256>` on any
`Store`.

```go
cas := &objstore.CAS{Store: store}
// or, with options:
cas, err := objstore.NewCAS(store, objstore.WithSpoolDir("/var/tmp"), objstore.WithRefreshAfter(time.Hour))
```

## Writing and reading

```go
sum, size, err := cas.Write(ctx, r, 10<<20) // at most 10 MiB
obj, err := cas.Open(ctx, sum)
```

`Write` spools the stream into a temporary file while it hashes it (constant
memory), then stores it under its SHA-256. A stream longer than `max` returns
`ErrTooLarge` and stores nothing; `max <= 0` means no limit. Writing content that
is already stored uploads nothing.

`Open` verifies: a read of the whole content from its start fails with
`ErrChecksum` when the stored bytes do not hash to the sum, and withholds the
last bytes so a download of damaged content ends in an error instead of
completing. Reads after a seek elsewhere are not checked.

## The refresh age

A blob's modification time is what garbage collection looks at. Writing
content that is already stored normally uploads nothing, so its time would
never move and a collector could delete a blob a new write has just relied on.
To avoid that, `Write` stores the content again, refreshing the time, when the
stored copy is older than the refresh age (30 minutes, `WithRefreshAfter`). The
clock is `WithClock`, for tests.

## Garbage collection

The CAS does not know what refers to its blobs: you do.

```go
removed, err := cas.GC(ctx, time.Now().Add(-time.Hour), func(sum string) bool {
    return db.IsReferenced(sum)
})
```

`GC` removes a blob only when it was last written before the cutoff **and** the
function reports it unreferenced. Choose a cutoff at least twice the refresh
age in the past. It needs a store that implements `Lister`. `Remove(ctx, sum,
before)` deletes one blob under the same age rule and `Sums` lists the stored
blobs.

## Verified

`objstore.Verified(store)` applies the same checks to any store whose keys end
in a SHA-256: `Put` to such a key uses the key's address as the checksum (a
different explicit one is `ErrChecksum`), and `Open` returns objects that verify
at the end. Other keys pass through. `CAS` already does this for its own keys.
