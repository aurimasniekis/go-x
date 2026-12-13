---
title: Rules and defaults
weight: 30
summary: "How keys are normalized and matched, every built-in rule, and how to add, exempt or replace rules for your own data."
---

A Redactor decides with two kinds of rules: key rules for
[`ReplaceAttr`](../redactor.go) and `IsSensitiveKey`, and value rules
for `Text`. [`New`](../redactor.go) starts from the built-in rules and
adds what the [options](../options.go) give.

## Key normalization

Before matching, a key and every configured key are normalized:

- ASCII letters are lowercased, and camelCase boundaries become `_`:
  `clientSecret` is `client_secret`, `APIKey` is `api_key`;
- `-`, spaces and `_` runs become one `_`: `X-Api-Key` is `x_api_key`;
- dots separate segments: exact and allowed keys also match the last
  segment alone, so `http.request.headers.cookie` matches the exact key
  `cookie`.

## Key rules

The first rule that applies decides:

| Rule | Option | Matches | Defaults |
| ---- | ------ | ------- | -------- |
| allowed | `WithAllowedKeys` | the key or its last segment; never sensitive | none |
| exact | `WithExactKeys` | the key or its last segment; every value hidden | `otp`, `pin`, `jwt`, `code_verifier`, `client_assertion` |
| suffix | `WithKeySuffixes` | the key, or `_` plus the suffix at its end | `token`, `auth`, `otp`, `totp`, `pin`, `signature`, `kek`, `dek`, `recovery_code`, `recovery_codes`, `pwd`, `pw`, `cvv`, `ssn` |
| fragment | `WithKeys` | anywhere in the key | `password`, `passwd`, `passphrase`, `secret`, `credential`, `private_key`, `privatekey`, `api_key`, `apikey`, `access_key`, `authorization`, `cookie`, `session_id`, `sessionid`, `dsn`, `connection_string`, `database_url`, `signing_key`, `encryption_key`, `hmac_key`, `master_key`, `ssh_key`, `auth_header`, `bearer`, `card_number`, `refresh_tokens`, `access_tokens` |

Under suffix and fragment matches, numbers, booleans, durations and times
stay visible (`token_count=3`, `password_set=true`), since such keys often
name a property of a secret rather than the secret. Under exact matches
every value is hidden, so numeric one-time codes and PINs never show.
A number logged under a suffix or fragment key such as
`slog.Int("password", 12345678)` therefore stays visible: use an exact key
or [`Secret`](../secret.go) for secret numbers.

The generic `code` is deliberately not a default: it usually means an exit
or status code. Applications that log OAuth authorization codes add it:

```go
r := redact.New(redact.WithExactKeys("code"))
```

## Value rules

`DefaultPatterns` and `DefaultTokenPrefixes` list the built-in value rules
(see [free text and errors](text.md)). The token prefixes cover common API
keys and access tokens: `sk-`, Stripe (`sk_live_`, `rk_live_`, ...),
GitHub (`ghp_`, `github_pat_`, ...), GitLab (`glpat-`), Slack (`xoxb-`,
...), Google API keys (`AIza`),
Hugging Face (`hf_`), npm (`npm_`), PyPI (`pypi-`) and webhook secrets
(`whsec_`). AWS access key IDs (`AKIA` or `ASIA` plus exactly 16 upper-case
letters or digits) are a pattern instead, so look-alike names such as
`ASIAPACIFIC_REGION_DEFAULT` are kept.

## Adding, exempting and replacing

Options add to the defaults; they never remove one. Exempt a key that the
defaults catch with `WithAllowedKeys`:

```go
r := redact.New(
    redact.WithKeys("vin", "email"),          // more fragments
    redact.WithAllowedKeys("secret_name"),    // a name, not a secret
)
```

To start from nothing, use `WithoutDefaults` and pick the built-in rules
you want back from the `Default*` functions, which return fresh copies:

```go
r := redact.New(
    redact.WithoutDefaults(),
    redact.WithKeys(redact.DefaultKeys()...),
    redact.WithPatterns(redact.DefaultPatterns()...),
)
```

Erring on the side of hiding too much is intended: a hidden value costs a
debugging step, a leaked one costs a credential rotation.
