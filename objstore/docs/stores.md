---
title: Stores
weight: 10
summary: "The Store contract and keys, Local and S3 backends, checksum and size errors, seeking and the optional Lister and Renamer interfaces."
---

A `objstore.Store` keeps blobs under slash-separated keys. It has four
methods and every backend implements them the same way.

## Keys

A key is 1 to 1024 bytes of valid UTF-8, without NUL, made of non-empty
segments separated by `/`. No segment is `.` or `..`, and there is no leading or
trailing slash. Anything else returns `ErrInvalidKey`.

## Putting

```go
err := store.Put(ctx, key, r, size, sha256Hex)
```

- `size` is the exact number of bytes `r` delivers. A reader that ends early
  returns `ErrSize`; `Local` also returns it for a reader with more bytes, `S3`
  ignores the excess.
- `sha256Hex` is the content's SHA-256 in lower-case hex. When it is set, the
  content must hash to it, otherwise `Put` returns `ErrChecksum`. `Local` checks
  while writing, `S3` sends it as the payload hash and the service refuses a
  mismatch. An empty string skips the check; a malformed one is `ErrChecksum`.
- A failed put stores nothing: no partial object, and an object that was
  already at the key stays as it was. A successful put replaces atomically.

## Opening

`Open` returns an `Object`: an `io.ReadSeekCloser` plus `Info()` with the key, size
and modification time. Close it. Seeking works on both backends: `Local` seeks
the file, `S3` turns the next read after a seek into a range request. An S3
object reads within the context given to `Open`.

`Stat` describes a key without opening it, `Delete` removes it and succeeds for a
missing key. A missing key is `ErrNotFound` from `Open` and `Stat`; it also
matches `fs.ErrNotExist`.

## Local

```go
store, err := objstore.NewLocal("/var/lib/app/blobs")
```

Objects are files below the directory, created if needed. Writes go to a
temporary file in `.objstore-tmp`, are synced and renamed into place, so readers
never see partial content. That folder name is reserved: it is not a valid
first key segment and listings skip it. Because the key space is the directory
tree, a key cannot be an object and a folder at once. Every file operation is
confined to the directory with `os.Root`: a symbolic link planted inside it
(or restored from a backup) that leads outside is never followed, and `Open`,
`Stat`, `Put`, `Delete` and `Rename` through it return `ErrInvalidKey`;
`List` skips links. Links that stay inside the directory still work. Deleting an object
removes the folders it leaves empty.

## S3

```go
client, err := s3.New(cfg) // github.com/aurimasniekis/go-x/s3
store := objstore.NewS3(client, objstore.WithKeyPrefix("tenant-1"))
```

`S3` works over one bucket of the `s3` module's client, whose network policy and
credentials apply. Uploads are a single PUT, so objects are limited to
`s3.MaxPutSize`. `WithKeyPrefix` places every key below a prefix so several
stores can share a bucket.

## Optional interfaces

Listing and renaming are not part of `Store` because not every backend can do
them cheaply. Find them by type assertion:

```go
if l, ok := store.(objstore.Lister); ok {
    for info, err := range l.List(ctx, "logs/") {
        if err != nil {
            return err
        }
        fmt.Println(info.Key, info.Size)
    }
}
```

- `Lister.List(ctx, prefix)` yields objects whose key starts with the prefix
  (plain string prefix), in key order, an error as the last element. `Local` and
  `S3` implement it. `Local` sorts all matches before yielding; `S3` pages lazily.
- `Renamer.Rename(ctx, from, to)` moves an object, replacing the target. Only
  `Local` implements it.

`Verified(store)` wraps a store and keeps whichever of the two it has. See
[Content-addressed storage](cas.md).
