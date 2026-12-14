// Package s3 is a small client for S3-compatible object stores (AWS S3,
// Cloudflare R2, MinIO) built on the standard library.
//
// Build a [Client] for one bucket with [New] and a [Config], then use
// [Client.Put], [Client.Get], [Client.GetRange], [Client.Stat],
// [Client.Delete], [Client.List] and [Client.ListPrefixes]. Requests are
// signed with AWS Signature Version 4. Uploads and downloads stream: nothing
// is buffered beyond the standard library's own, so objects of any size
// (up to [MaxPutSize] per Put) move in constant memory.
//
// Addressing is path style (<endpoint>/<bucket>/<key>, [Config].PathStyle) or
// virtual-hosted (<bucket>.<endpoint host>/<key>). Both are supported on any
// endpoint.
//
// The network is locked down by default through [github.com/aurimasniekis/go-x/netpolicy]: https only, TLS
// 1.2 or later verified against the system roots plus [Config].CABundlePEM,
// no proxy, no redirects (a 3xx answer is returned as an *[Error]), and
// connections to private, loopback, link-local and metadata addresses
// refused at dial time. Relax the address and scheme rules deliberately with
// [Config].Policy, for example a MinIO on a private network.
//
// Failures from the service are *[Error] values carrying the HTTP status, the
// S3 error code and the request ID; [ErrNotFound] matches a missing object
// through [errors.Is]. The secret key is a [github.com/aurimasniekis/go-x/redact.Secret] and never appears
// in errors.
//
// A [Client] is safe for concurrent use and has no zero value: build it with
// [New]. Package s3test provides an in-memory fake service for tests.
package s3
