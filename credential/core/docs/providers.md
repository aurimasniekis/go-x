---
title: Providers and refresh
weight: 10
summary: "Where secrets come from: built-in providers, settings stores, OAuth accounts, and how refresh works."
---

A `Provider` returns the current `Material`: the secret, a username for
`Basic`, an expiry if it is known, and a `Version`. The version is not secret;
it changes when the secret does.

## Built-in providers

| Provider | Source | Sees a change |
| -------- | ------ | ------------- |
| `Static(secret)` | A value given at start | Never |
| `Env(name)` | An environment variable | On the next request |
| `File(path)` | A file, trailing line breaks removed | On the next request |
| `Func` | Your function | Whenever the function does |

Rotate a file by writing a new one and renaming it over the old one. A read
during an in-place write can return part of the secret.

`WithUsername` sets the username of the first three.

## Refresh

The broker does not keep material. It asks the provider for each request, but
never twice at once for one binding: requests that arrive while a call is
running share its result. A provider that fetches from a server must therefore
keep what it fetched until it expires.

The call has its own timeout (`WithTimeout`, 30 seconds by default) and is not
canceled when the request that started it is, so a provider that rotates a
refresh token can finish storing it. Its context is a new one with no value of
any request: **material depends only on the binding**, never on who asked,
because callers share one call. Use one binding for each account. Honor the context: while a call has not
returned, its binding hands out nothing else.

When an upstream answers 401, `done(401)` marks that version as refused. The
next call gets it as `stale`:

- A provider that can refresh returns a newer version, or an error wrapping
  `ErrUnavailable`. It must set `Version`, or a refusal cannot be passed on.
- A provider that cannot returns the same material. The broker uses it, because
  one 401 must not disable a static credential for good.

Material past its `ExpiresAt` is never attached: the provider is asked once for
a newer one, and otherwise the request is refused.

`Broker.Attach` does not send or replay anything. `Broker.Transport` retries
once after a 401, if there is then another secret or username and the body can
be sent again. A [pool](pools.md) is never retried.

Apart from that, the base transport may [send a request again](pools.md#resends-by-the-base-transport)
by itself, with the same credential.

Keep `Version` the same until the secret is replaced: a 401 for a version that a
later call has replaced does not mark it refused.

`Broker.Replace` starts refresh state anew. A 401 for a request attached before
it is not passed on to the new binding, except by `Transport`.

## Errors

The error of a failed call wraps `ErrUnavailable` and the provider's error, so
`errors.Is` still finds it. The message leaves the provider's text out, because
the broker cannot know that it holds no secret. Log inside your provider if you
need the reason in your logs.

## A settings store

`Func` connects [`settings`](../../../settings) without this module importing it.

```go
// Upstream is the settings section that holds an upstream account.
type Upstream struct {
    Username string `json:"username"`
}

// fromSettings provides the secret named "token" of a settings section, with
// the user name saved beside it. db is a pool to read from.
func fromSettings(db *sql.DB, section *settings.Section[Upstream]) credential.Func {
    return func(ctx context.Context, _ string) (credential.Material, error) {
        // One transaction, so that a write cannot come between the two reads
        // and pair an old user name with a new secret.
        tx, err := db.BeginTx(ctx, nil)
        if err != nil {
            return credential.Material{}, fmt.Errorf("read settings: %w", err)
        }
        defer func() { _ = tx.Rollback() }()
        values, version, err := section.Get(ctx, tx)
        if err != nil {
            return credential.Material{}, fmt.Errorf("read settings: %w", err)
        }
        secret, err := section.Secret(ctx, tx, "token")
        if err != nil {
            return credential.Material{}, fmt.Errorf("read secret: %w", err)
        }
        return credential.Material{
            Secret:   secret,
            Username: values.Username,
            Version:  fmt.Sprint(version),
        }, nil
    }
}
```

Use one binding per tenant and section. A settings store does not refresh, so
after a 401 this returns the same secret until someone writes a new one.

## An OAuth account

The same for [`auth/oauthclient`](../../../auth/oauthclient), which already
refreshes expiring tokens and stores rotated refresh tokens. The version is a
digest of the access token, which is safe for a long random value but not for a
password.

```go
// fromOAuth provides the access token of one connected account, and asks for
// a new one after the upstream refused it.
func fromOAuth(manager *oauthclient.Manager, owner string) credential.Func {
    var mu sync.Mutex
    var last redact.Secret[string] // the token handed out last

    version := func(token string) string {
        sum := sha256.Sum256([]byte(token))
        return hex.EncodeToString(sum[:8])
    }
    return func(ctx context.Context, stale string) (credential.Material, error) {
        mu.Lock()
        previous := last.Reveal()
        mu.Unlock()

        var token *oauth2.Token
        var err error
        if stale != "" && stale == version(previous) {
            token, err = manager.Refresh(ctx, owner, previous)
        } else {
            token, err = manager.Token(ctx, owner)
        }
        if err != nil {
            return credential.Material{}, fmt.Errorf("oauth account: %w", err)
        }

        mu.Lock()
        last = redact.NewSecret(token.AccessToken)
        mu.Unlock()
        return credential.Material{
            Secret:    redact.NewSecret(token.AccessToken),
            ExpiresAt: token.Expiry,
            Version:   version(token.AccessToken),
        }, nil
    }
}
```

An error such as `oauthclient.ErrReauthRequired` reaches the caller of
`Attach` through `errors.Is`.
