// Package s3test is an in-memory fake S3 service for testing code that uses
// package s3, without the network or a real provider.
//
// [New] starts a TLS server that checks the AWS Signature Version 4 of every
// request and serves PUT, ranged and whole GET, HEAD, DELETE and paginated
// ListObjectsV2, in both path-style and virtual-hosted addressing. Objects
// live in memory; seed them with [Server.SetObject] and inspect them with
// [Server.Object] and [Server.Keys]. [Server.Fail] injects errors and
// redirects, [Server.PageSize] forces continuation tokens.
//
// [Server.Client] builds a ready client for either style, and [Run] is a
// conformance suite any client can be put through. A Server is safe for
// concurrent use. It makes no network connections beyond loopback.
package s3test
