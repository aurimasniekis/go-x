---
title: Compatible endpoints and credentials
weight: 50
summary: "Pointing the client at another base URL, naming it, adding headers and beta flags, rotating keys and supplying an HTTP client."
---

## Another endpoint

Several vendors expose the Messages protocol. Give the client the base URL (the path `/v1/messages` is appended) and a name, which becomes `Name()` and the provider of every error:

```go
c := anthropic.New(
    anthropic.WithName("deepseek"),
    anthropic.WithBaseURL("https://api.deepseek.com/anthropic"),
    anthropic.WithAPIKey(key),
)
```

Features an endpoint lacks come back as API errors; capabilities are reported by `Models` when the endpoint lists them. `WithHeader` adds a static header (it cannot override `x-api-key`, `anthropic-version`, `anthropic-beta`, `content-type` or `accept`); with no key configured no `x-api-key` is sent, which suits gateways that authenticate themselves.

## Versions and betas

`WithVersion` sets `anthropic-version` (default 2023-06-01). `WithBeta("files-api-2025-04-14")` sends `anthropic-beta` on every request; features that need a beta header, such as file IDs in `Media.FileID`, only work when you set it. Request fields this module does not model go in `Request.Extra`.

## Keys

`WithAPIKey` stores the key where no formatting verb prints it. `WithKeyFunc` is called before each request, for rotation or a vault; its error fails the call with an authentication error and nothing is sent. Error messages are scrubbed of the key.

## HTTP client

`WithHTTPClient` supplies the transport (proxies, TLS, instrumentation). Redirects are never followed, because Go would send `x-api-key` to the new host; a copy of your client with redirects off is used unless it sets `CheckRedirect`. Do not set `http.Client.Timeout` for streams, which would cut long replies; use the context. There is no outbound address policy here: restrict destinations in the transport if you take base URLs from untrusted input.

## Testing

Point `WithBaseURL` at an `httptest.Server`, or use `coretest.Fake` from `llm/core` where the application only depends on `core.Provider`. `WithClock` takes a fake clock to test idle timeouts and HTTP-date Retry-After without sleeping.
