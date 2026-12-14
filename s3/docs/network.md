---
title: Addressing and network policy
weight: 20
summary: "Path-style versus virtual-hosted URLs, configuring AWS S3, Cloudflare R2 and MinIO, allowing private networks or plain http on purpose, and adding a custom CA."
---

## Path style or virtual-hosted

| Style | URL | Set |
| ----- | --- | --- |
| Virtual-hosted (default) | `https://<bucket>.<endpoint host>/<key>` | `PathStyle: false` |
| Path style | `https://<endpoint host>/<bucket>/<key>` | `PathStyle: true` |

Both work against any endpoint; pick what the service wants. Virtual-hosted
needs the bucket name to resolve under the endpoint's domain, so use path style
for IP-literal endpoints, `localhost` and most self-hosted servers. Bucket names
are 3 to 63 lowercase letters, digits, dots and hyphens.

## Providers

```go
// AWS S3
s3.Config{Endpoint: "https://s3.eu-central-1.amazonaws.com", Region: "eu-central-1", ...}

// Cloudflare R2 (virtual-hosted or path style both work)
s3.Config{Endpoint: "https://<account>.r2.cloudflarestorage.com", Region: "auto", PathStyle: true, ...}

// MinIO on a private network
s3.Config{Endpoint: "https://minio.internal:9000", PathStyle: true,
    Policy: &netpolicy.Policy{AllowPrivate: true}, ...}
```

## What the client refuses

The client uses `netpolicy.Policy.StreamingClient`, so by default:

- Only https. `Policy.AllowHTTP` allows plain http for chosen hosts (local
  development). `New` returns `netpolicy.ErrScheme` otherwise.
- Only public addresses, checked after DNS resolution and right before the
  socket connects, so DNS rebinding cannot reach a private address. Loopback,
  private, link-local and cloud-metadata addresses fail with
  `netpolicy.ErrBlockedAddress`. Set `Policy.AllowPrivate` for an endpoint on a
  private network, or `Policy.AllowPrefixes` for one exact range. An IP-literal
  endpoint is checked by `New` itself.
- No proxy, whatever `HTTPS_PROXY` says.
- No redirects: a 3xx response is returned as an `*s3.Error`.
- TLS 1.2 or later, verified against the system roots. Verification is never
  turned off.

There is no total request timeout, so large transfers can take as long as they
need; cancel the context to stop one. `WithHeaderTimeout` bounds the wait for
response headers.

## Private certificate authorities

`Config.CABundlePEM` takes one or more PEM certificates, trusted in addition
to the system roots (and to `Policy.ExtraRoots`). The caller's `Policy` is not
modified.

```go
cfg.CABundlePEM, err = os.ReadFile("minio-ca.pem")
```
