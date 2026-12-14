---
title: Testing with s3test
weight: 30
summary: "Use the in-memory, signature-checking fake service in both addressing styles: seed and inspect objects, force failures and redirects, small listing pages, and the conformance suite."
---

Package `s3/s3test` is a fake S3 service for tests. It needs no network
beyond loopback, no provider and no credentials worth protecting.

```go
srv := s3test.New(t, "AKIATEST")

c := srv.Client(t, "my-bucket", true)  // path style
v := srv.Client(t, "my-bucket", false) // virtual-hosted style

srv.SetObject("my-bucket", "seed.txt", []byte("hello"))
err := c.Put(ctx, "new.txt", r, size, nil)
data, ok := srv.Object("my-bucket", "new.txt")
keys := srv.Keys("my-bucket")
```

- The server verifies the SigV4 signature of every request (secret
  `s3test.SecretKey`), and a PUT body against its `x-amz-content-sha256`.
  Unsigned or wrongly signed requests get `SignatureDoesNotMatch`.
- Path style runs the real client stack: TLS to `srv.URL()` trusting
  `srv.CAPEM()`, with a policy allowing private addresses. Virtual-hosted
  style uses `srv.VirtualURL()` (a name that does not resolve) with
  `srv.HTTPClient()`, which reaches the fake whatever the host name is.
  `srv.Config(bucket, pathStyle)` returns the configuration if you build the
  client yourself.
- `srv.PageSize(2)` makes listings paginate. `srv.SetModTime` ages an object;
  other objects carry `s3test.ModTime()`.
- `srv.Fail(func(r *http.Request) int)` answers chosen requests with a status:
  500 gives an `InternalError`, 3xx a redirect to another host (the client must
  not follow it). `srv.Requests()` and `srv.Ranges()` count what arrived.

## Conformance suite

`s3test.Run(t, newClient)` runs put, get, ranges, stat, delete and listing
against any client, so one suite covers both styles, or a real provider when you
point it at a scratch bucket:

```go
s3test.Run(t, func(t *testing.T) *s3.Client { return srv.Client(t, "my-bucket", false) })
```
