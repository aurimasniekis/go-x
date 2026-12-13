# redact

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/redact.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/redact)

Keep secrets out of logs and errors: a `Secret` wrapper that never prints
its value, sensitive key detection for `slog`, credential patterns for free
text, and registered secrets. Standard library only.

## Install

```sh
go get github.com/aurimasniekis/go-x/redact@latest
```

## Usage

Plug a `Redactor` into `slog`:

```go
r := redact.New()
r.Add(cfg.DatabasePassword)   // mask this value wherever it appears

log := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{
    ReplaceAttr: r.ReplaceAttr,
}))

log.Info("login", "user", "alice", "password", pw, "token_count", 3)
// {"level":"INFO","msg":"login","user":"alice","password":"[REDACTED]","token_count":3}
```

Mask free text, such as an error before it goes into an HTTP response:

```go
r.Text("dial postgres://app:hunter2@db/app: refused")
// "dial postgres://app:[REDACTED]@db/app: refused"
```

Hold secrets in a `Secret`, so printing, logging or encoding never shows
them:

```go
type Config struct {
    APIKey redact.Secret[string] `json:"api_key"` // decodes from JSON
}

fmt.Printf("%+v", cfg)          // {APIKey:[REDACTED]}
req.Header.Set("X-Api-Key", cfg.APIKey.Reveal())
```

## Behavior

- **Sensitive keys**: keys are normalized (`clientSecret`, `client-secret`
  and `CLIENT_SECRET` are the same) and matched by fragment (`password`,
  `secret`, `api_key`, ...), suffix (`token`, `auth`, `signature`, ...)
  or exact name (`otp`, `pin`, `code_verifier`, ...). A group with a
  sensitive name hides all its members. `WithAllowedKeys` exempts names.
- **Numbers stay visible** under keys that only contain or end with a
  sensitive word (`token_count=3`); under exact keys every value is hidden
  (`pin=1234` is not logged).
- **Free text**: registered secrets, then the value patterns in order, then
  token prefixes. Patterns with a group named `secret` mask only that
  group, so `access_token=[REDACTED]` keeps its name; there are no
  positional special cases, so adding a pattern never changes another.
- **Fail closed**: `Secret` hides its value for every `fmt` verb, and its
  JSON decoding errors never quote the input.
- **Zero values and concurrency**: the zero `Redactor` has the default rules.
  A `Redactor` is safe for concurrent use, including `Add` while logging.

Redaction is a safety net: rules catch common shapes of secrets, not all of
them. Guides: [logging with slog](docs/logging.md),
[free text and errors](docs/text.md) and
[rules and defaults](docs/rules.md).

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md). See the repository's
[versioning policy](https://aurimasniekis.github.io/go-x/docs/versioning/).
