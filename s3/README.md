# s3

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/s3.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/s3)

S3-compatible object client (AWS S3, R2, MinIO) on the standard library: SigV4, path-style and virtual-hosted URLs, streaming put and get, ranges, paginated listing, no redirects and private-network refusal.

## Install

```sh
go get github.com/aurimasniekis/go-x/s3@latest
```

## Usage

```go
c, err := s3.New(s3.Config{
    Endpoint:  "https://s3.eu-central-1.amazonaws.com",
    Region:    "eu-central-1",
    Bucket:    "my-backups",
    AccessKey: "AKIAEXAMPLE",
    SecretKey: redact.NewSecret(secret),
})
if err != nil {
    return err
}

// Stream an upload; the service verifies the SHA-256.
err = c.Put(ctx, "db/2024-01-02.dump", file, size, sum[:])

// Stream a download, or just a byte range.
body, size, err := c.Get(ctx, "db/2024-01-02.dump")
tail, n, err := c.GetRange(ctx, "db/2024-01-02.dump", 1<<20, -1)

// Missing objects match s3.ErrNotFound; other failures are *s3.Error.
if _, err := c.Stat(ctx, "nope"); errors.Is(err, s3.ErrNotFound) { /* ... */ }

// Paginated listing is an iterator.
for o, err := range c.List(ctx, "db/") {
    if err != nil {
        return err
    }
    fmt.Println(o.Key, o.Size, o.LastModified)
}
```

- Both addressing styles work on any endpoint: `PathStyle: true` gives
  `<endpoint>/<bucket>/<key>`, the default gives `<bucket>.<endpoint host>/<key>`.
- Locked down by default through [netpolicy](../netpolicy/): https only, no
  proxy, no redirects, and private, loopback and metadata addresses refused at
  connect time. `Config.Policy` relaxes this on purpose (a MinIO on a private
  network); `Config.CABundlePEM` adds trusted CAs.
- Test against the in-memory, signature-checking fake in `s3/s3test`.

## Guides

- [Getting started](docs/getting-started.md): configure, upload, download, list and handle errors.
- [Addressing and network policy](docs/network.md): path-style versus virtual-hosted, R2 and MinIO, private networks, custom CAs.
- [Testing with s3test](docs/testing.md): the fake service, fault injection and the conformance suite.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
