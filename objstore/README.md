# objstore

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/objstore.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/objstore)

Blob store interface with local-disk and S3 backends: checksum-verified puts, seekable objects, copy and migrate between backends, and content-addressed storage with deduplication and GC.

## Install

```sh
go get github.com/aurimasniekis/go-x/objstore@latest
```

The module depends on the standard library and on
[`s3`](../s3/README.md) from this repository.

## Usage

```go
store, err := objstore.NewLocal("/var/lib/app/blobs") // or objstore.NewS3(client)
if err != nil {
    return err
}

// Put checks the SHA-256 (and the size) and stores nothing on a mismatch.
err = store.Put(ctx, "docs/hello.txt", bytes.NewReader(data), int64(len(data)), sha256Hex)
if errors.Is(err, objstore.ErrChecksum) {
    // the content was damaged in transit
}

// Open returns a seekable reader: ranges work on both backends.
obj, err := store.Open(ctx, "docs/hello.txt")
if errors.Is(err, objstore.ErrNotFound) {
    // no such object
}
defer obj.Close()
http.ServeContent(w, r, "hello.txt", obj.Info().ModTime, obj)
```

Content-addressed storage with deduplication and garbage collection:

```go
cas := &objstore.CAS{Store: store}
sum, size, err := cas.Write(ctx, upload, 10<<20) // at most 10 MiB; same bytes are stored once
obj, err := cas.Open(ctx, sum)                   // reads are verified against sum
removed, err := cas.GC(ctx, time.Now().Add(-time.Hour), isReferenced)
```

Moving data between backends:

```go
report, err := objstore.Migrate(ctx, s3Store, localStore, "attachments/", objstore.WithRemoveSource(true))
```

`List` and `Rename` are optional: assert `store.(objstore.Lister)` and
`store.(objstore.Renamer)`. `Local` has both, `S3` has `List`.

## Guides

- [Stores](docs/stores.md): the `Store` contract, `Local`, `S3`, errors and the optional interfaces.
- [Content-addressed storage](docs/cas.md): `CAS`, deduplication, verified reads and garbage collection.
- [Copy and migrate](docs/migrate.md): moving objects between backends, dry runs and moving a store to S3.
- [Testing](docs/testing.md): the `storetest` conformance suite and testing code that uses a store.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
