# auth/oauthclient

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/auth/oauthclient.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/auth/oauthclient)

Token manager for connected third-party OAuth 2.0 accounts: authorization code with PKCE, single-flight refresh, refresh token rotation, reauth state and sealed SQLite or memory storage.

Use it when your application holds a user's tokens for an external API. It is
the client side: for an authorization server see [auth/oauth](../oauth), and
for signing users in with OpenID Connect see [auth/oidc](../oidc).

- One refresh per account at a time, however many callers need a token.
- A rotated refresh token is stored before the new access token is used.
- `invalid_grant` marks the account `reauth_required`; the dead token is not
  presented again, and only a successful new connect clears the state.
- Transient failures are retried with backoff.
- Tokens are sealed (for example with [keyring](../../keyring)) before they
  reach the store.
- Generic: it works from an `oauth2.Config` and makes no provider-specific
  calls.

## Install

```sh
go get github.com/aurimasniekis/go-x/auth/oauthclient@latest
```

## Usage

```go
if err := oauthclient.Install(ctx, db); err != nil { ... } // db is a *sqlitedb.DB
store, err := oauthclient.NewSQLiteStore(db)

m, err := oauthclient.New(&oauth2.Config{
    ClientID:     clientID,
    ClientSecret: clientSecret,
    RedirectURL:  "https://app.example.com/oauth/callback",
    Scopes:       []string{"profile.read"},
    Endpoint: oauth2.Endpoint{
        AuthURL:  "https://provider.example.com/authorize",
        TokenURL: "https://provider.example.com/token",
    },
}, store, kr.Sealer("oauth"), // a *keyring.Keyring
    oauthclient.WithRevocationURL("https://provider.example.com/revoke"))

// "Connect" button: redirect the signed-in user.
authURL, err := m.Connect(ctx, userID)

// Callback handler, for the same signed-in user.
account, err := m.Callback(r.Context(), userID, r.URL.Query())

// Calling the API.
resp, err := m.Client(userID).Do(req)
if errors.Is(err, oauthclient.ErrReauthRequired) {
    // ask the user to connect again
}
```

The `owner` argument (`userID` above) is your own ID of the user or tenant;
there is one account per owner and provider.

## Guides

- [Connecting and disconnecting](docs/connecting.md): the two HTTP handlers,
  callback errors and revocation.
- [Tokens, refresh and reauthorization](docs/tokens.md): refresh timing,
  rotation, failures and options.
- [Storage and sealing](docs/storage.md): SQLite tables, migrations, key
  handling, several processes and custom stores.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
