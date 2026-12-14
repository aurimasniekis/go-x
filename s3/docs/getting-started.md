---
title: Getting started
weight: 10
summary: "Configure a client for one bucket, upload and download with streaming and ranges, list objects and prefixes with iterators, and handle errors with ErrNotFound and *Error."
---

A `*s3.Client` talks to one bucket. Build it once with `s3.New` and share
it between goroutines.

## Configure

```go
c, err := s3.New(s3.Config{
    Endpoint:  "https://s3.eu-central-1.amazonaws.com",
    Region:    "eu-central-1",   // default "us-east-1"; Cloudflare R2 uses "auto"
    Bucket:    "my-backups",
    AccessKey: accessKeyID,
    SecretKey: redact.NewSecret(secret),
})
```

`New` validates the configuration and makes no request. Errors wrap
`s3.ErrInvalidOption` (bad endpoint, bucket name, missing credentials, bad CA
bundle) or a `netpolicy` error when the policy refuses the endpoint. Options:
`WithClock` (signing time, for tests), `WithHeaderTimeout` (default 30 s),
`WithHTTPClient` (tests and custom transports; it bypasses the address
policy).

## Upload

`Put` streams the reader; it never buffers the object. Give it the exact
size, and the raw SHA-256 if you have it so the service verifies the upload:

```go
sum := sha256.Sum256(data)
err := c.Put(ctx, "backups/db.dump", bytes.NewReader(data), int64(len(data)), sum[:])
```

Pass `nil` for the hash to send the body unsigned (`UNSIGNED-PAYLOAD`, fine
over TLS). One Put is limited to `s3.MaxPutSize` (5 GiB); there is no
multipart upload. A Put is not retried, because the reader may not rewind.

## Download

```go
body, size, err := c.Get(ctx, key)      // stream; close the body
part, n, err := c.GetRange(ctx, key, 4096, 1024) // 1024 bytes from offset 4096
rest, n, err := c.GetRange(ctx, key, 4096, -1)   // to the end
info, err := c.Stat(ctx, key)           // size and modification time, no body
```

A range past the end of the object is an `*s3.Error` with status 416. A
server that ignores the Range header gives `s3.ErrRangeNotHonored`.

## List

```go
for o, err := range c.List(ctx, "backups/") { ... }         // every object under a prefix
for p, err := range c.ListPrefixes(ctx, "backups/") { ... } // one level of "folders"
```

Pages (up to 1000 entries) are fetched as the loop advances; `break` stops
the requests. A failure arrives as the last element with a non-nil error.

## Errors

```go
_, err := c.Stat(ctx, key)
switch {
case errors.Is(err, s3.ErrNotFound):
    // no such object
case err != nil:
    var se *s3.Error
    if errors.As(err, &se) {
        log.Printf("S3 %s (HTTP %d, request %s)", se.Code, se.Status, se.RequestID)
    }
}
```

`ErrListLoop` (a repeated continuation token) and `ErrListIncomplete` (a
truncated listing with no token) end a listing that cannot be completed.
A `403` with code `RequestTimeTooSkewed` means the client clock is more than
15 minutes off: fix the clock. `Get` and `GetRange` report size -1 when the
server sent a chunked response. Keys may not contain `.` or `..` path segments,
exceed 1024 bytes or be invalid UTF-8; a leading `/` is sent as is. Buckets with
dots need `PathStyle`; `WithHeaderTimeout` is ignored with `WithHTTPClient`.

`Delete` treats a missing object as success. Transport failures (DNS, TLS,
refused connections, cancelled contexts) are returned wrapped, so
`errors.Is(err, context.Canceled)` works. A 3xx answer is never followed: it
comes back as an `*s3.Error` with the 3xx status. Redirects usually mean the
region or the endpoint is wrong.
