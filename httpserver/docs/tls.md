---
title: TLS certificates from files
weight: 40
summary: "Serve a certificate and key from files with CertReloader, pick up renewals without a restart, and what happens when a replacement is broken."
---

Certificates are renewed while a server runs. [`CertReloader`](../certreload.go)
serves a certificate and key from a pair of files and switches to a renewed
pair without a restart.

## Use

```go
r, err := httpserver.NewCertReloader("tls.crt", "tls.key",
    httpserver.WithCertLogger(logger),
    httpserver.WithCertErrorFunc(func(err error) { alerts.Inc() }))
if err != nil {
    return err // no valid first certificate: do not start
}
srv := httpserver.New(handler, httpserver.Config{Addr: ":8443", TLS: r.TLSConfig()})
g.Add("public", srv) // Group serves it with TLS; no cert files passed to ServeTLS
```

`TLSConfig` returns a config with `GetCertificate` set and a TLS 1.2
minimum. Do not also set `Certificates`.

## When files are re-read

- On a handshake, if either file's modification time or size differs from
  the last attempt. An unchanged pair costs two `stat` calls.
- On `r.Reload()`, always. Use it from a SIGHUP handler or an admin
  endpoint; it also catches replacements that keep the same size and
  timestamp.

There is no polling goroutine, so a renewed certificate is used from the
first handshake after the files change.

## Broken replacements

If the new pair cannot be read, is malformed, or the key does not match the
certificate, handshakes keep getting the last good certificate. The error
(wrapping the cause) goes to the logger at Error level and to the
`WithCertErrorFunc` callback, once per change: the same broken files are not
retried or reported on every handshake. `Reload` returns the error to its
caller instead. The next file change is tried again.

Replace files atomically (write a temporary file, then rename it) so a
handshake never sees half a file. A moment where the new certificate is in
place but the old key still is reported as a mismatch error and recovers on
the next change.
