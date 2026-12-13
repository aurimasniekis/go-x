---
title: Free text and errors
weight: 20
summary: "How Text masks registered secrets, credential patterns and prefixed API keys in error messages, URLs and other free text, and how to add your own patterns."
---

[`Redactor.Text`](../redactor.go) masks secrets inside any string: error
messages, URLs, command output, a response body you are about to log. Use
it before text leaves the process, for example in an HTTP error response:

```go
http.Error(w, r.Text(err.Error()), http.StatusBadGateway)
```

## The three passes

Text runs three passes, in this order:

1. **Registered secrets.** Values added with `Add` are masked wherever
   they appear, matched exactly and case-sensitively. All occurrences are
   found first, overlapping ones included, and each run of them becomes one
   `[REDACTED]`, so no piece of a secret is left visible.
2. **Value patterns**, in order: `DefaultPatterns`, then those added with
   `WithPatterns`.
3. **Token prefixes**: an API key recognized by its prefix keeps the prefix
   and loses the rest, so `ghp_...` becomes `ghp_[REDACTED]`.

Text without secrets comes back unchanged.

## Register what you know

Patterns guess; registered secrets are certain. Register every secret the
program reads from its configuration as soon as it is loaded:

```go
r.Add(cfg.DatabasePassword.Reveal(), cfg.SMTPPassword.Reveal())
```

Empty values are ignored. A very short value would mask every occurrence of
it in unrelated text, so register real secrets only.

## Default patterns

| Input | Output |
| ----- | ------ |
| `Authorization: Bearer abcdef123456` | `Authorization: Bearer [REDACTED]` |
| `postgres://app:hunter2@db/app` | `postgres://app:[REDACTED]@db/app` |
| `https://h/cb?code=abc&state=x` | `https://h/cb?code=[REDACTED]&state=x` |
| `client_secret=abc password=xyz` | `client_secret=[REDACTED] password=[REDACTED]` |
| `{"api_key":"abc"}` | `{"api_key":"[REDACTED]"}` |
| a JSON Web Token | `[REDACTED]` |
| a PEM private key block; without its END line, everything from BEGIN to the end of the text | `[REDACTED]` |
| `password="a b" token='x'`, `password=%q` output | `password="[REDACTED]" token='[REDACTED]'` |
| `Authorization: Token abc`, `Cookie: a=b`, `X-Api-Key: abc` (header lines, rest of the line) | `Authorization: Token [REDACTED]`, `Cookie: [REDACTED]`, `X-Api-Key: [REDACTED]` |
| `postgres://u:p@ss@host/db` (password up to the last `@`) | `postgres://u:[REDACTED]@host/db` |
| `AKIA` + 16 characters | `AKIA[REDACTED]` |
| `token_count=3`, `status_code=200`, `Basic authentication failed` | unchanged |

## Quotes

A quoted value (`password="a b"`, `token='x'`) is masked up to its closing
quote; an empty one stays as it is. A quote that is never closed masks the
rest of the line, never more. Escaped quotes work at any depth: in
`password=\"a\\\"b\"` and in a value encoded again with more backslashes, the
value ends at the quote with as many backslashes as the opening one, and
quotes with more belong to the value. A value that ends in a literal backslash
still closes correctly. Escaped single quotes (`password=\'x y\'`) are
masked the same way.

## What Text does not cover

- `key: value` and `key = value` with spaces are masked only for the header
  names above (`Authorization`, `Proxy-Authorization`, `Cookie`,
  `Set-Cookie`, `X-Api-Key`, `X-Auth-Token`); `password: hunter2` in prose is
  not. Log structured attributes (they are masked by key) or register the
  secret with `Add`. When a space follows `=` after `Authorization` or
  another non-cookie header name, a token shaped like `name=value` is taken
  for the next field and left as it is (`authorization= user=alice`); after
  `Cookie` and `Set-Cookie` it is the cookie, and it is masked
  (`cookie= [REDACTED]`).
- A bare `Basic <credential>` is masked only when the credential is padded
  with `=` or at least 16 characters long; inside an `Authorization` header
  every length is masked.
- URL userinfo is matched up to the last `@` before `/`, `?`, `#` or white
  space. A password containing `/`, `?` or `#` (invalid unencoded) is not
  matched.

## Add your own patterns

Give a regular expression to `WithPatterns`. Name the part to hide
`secret` and the rest of the match stays readable:

```go
r := redact.New(redact.WithPatterns(
    regexp.MustCompile(`\bvin=(?P<secret>[A-HJ-NPR-Z0-9]{17})\b`),
))
r.Text("vin=1HGCM82633A004352") // "vin=[REDACTED]"
```

Without a `secret` group the whole match is masked. A pattern may have
several `secret` groups. Patterns are independent of each other: their
order only decides which one sees the text first.

For your own API key formats, prefer `WithTokenPrefixes`:

```go
r := redact.New(redact.WithTokenPrefixes("acme_live_"))
r.Text("key acme_live_4f9a1c2e7b3d8e6f0a5b") // "key acme_live_[REDACTED]"
```

A prefix matches when at least 16 token characters (letters, digits, `_`,
`-` and `.`) follow it.

## Size

`Text` runs in time linear in the length of its input, but the patterns are
not free: adversarial text such as long runs of `?key=` takes a few hundred
milliseconds per MiB. Do not run it on unbounded bodies; cut them to a
sensible size first.
