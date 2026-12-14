---
title: Testing
weight: 40
summary: "Run the storetest conformance suite against your own Store, and test code that uses a store with Local over t.TempDir or S3 over s3test."
---

## Conformance suite

Package `objstore/storetest` checks that a `Store` behaves like the others:

```go
func TestMyStore(t *testing.T) {
    storetest.Run(t, func(t *testing.T) objstore.Store {
        return newMyStore(t) // a fresh, empty store each call
    })
}
```

It covers puts with checksum and size checks (and that failures leave
nothing), seeking, missing keys, replacement, deletion, key validation,
cancelled contexts and concurrent use, and runs the listing and rename cases
when the store implements `Lister` or `Renamer`. Cases run in parallel, one
store each, so the constructor must hand out isolated stores.

## Testing code that uses a store

A `Local` over `t.TempDir()` is the simplest store: no network, real files.

For S3 behavior use `s3test` from the `s3` module, a fake service that checks
signatures and payload hashes:

```go
srv := s3test.New(t, "AKIATEST")
store := objstore.NewS3(srv.Client(t, "bucket", true))
```

`srv.Keys("bucket")` shows what was stored and `srv.SetModTime` ages an object
for garbage-collection tests.

To test your error handling, wrap a store in a type of your own that overrides
one method (as `failingStore` does in this module's tests) and returns the
failure you need.
