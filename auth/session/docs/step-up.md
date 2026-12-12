---
title: Second factors and step-up
weight: 20
summary: "Use limited sessions while a second factor is pending, rotate on every privilege change, and require a recent password or second factor before sensitive actions."
---

The module does not verify passwords or second factors; it records what
the application verified and when, and enforces it.

## Limited sessions

When a user with a second factor passes the password, create a
**limited** session:

```go
token, s, err := m.Create(ctx, session.CreateInput{UserID: user.ID, Method: "password", Limited: true})
```

A limited session is a real session (it has a cookie, a CSRF token and
the usual lifetimes) but it must only reach the second-factor pages.
Check it in your authorization layer:

```go
s, ok := session.FromContext(r.Context())
switch {
case !ok:
    // not signed in
case s.Limited:
    // only the second-factor and sign-out routes
}
```

Use the same state for users who must enroll in a second factor before
they may continue.

When the second factor is right, **rotate** the session:

```go
token, s, err = m.Rotate(ctx, token, session.RotateInput{MFA: true})
if err != nil {
    return err
}
http.SetCookie(w, cookie.New(token))
```

`Rotate` revokes the old session and creates a new one with a new token,
ID and CSRF secret, so a token that leaked or was planted before the
second factor is worthless after it. With `MFA: true` the new session
has `MFAAt` set and `Limited` cleared. If the user passed both factors in
one step (for example a federated sign-in that asserts MFA), create the
session with `MFA: true` instead.

Rotate on every other privilege change too: a role change, switching to
an administrator mode, linking an identity.

## Recent authentication

Some actions need proof that the person at the keyboard is the account
owner right now: changing the password or e-mail address, managing
second factors, creating API tokens, deleting the account. Check them
with `RequireRecent`:

```go
switch err := m.RequireRecent(s, needSecondFactor); {
case errors.Is(err, session.ErrReauthRequired):
    // ask for the password again
case errors.Is(err, session.ErrMFARequired):
    // ask for the second factor again
case err != nil:
    return err
}
```

The window is 5 minutes by default (`WithReauthWindow`). After the user
passes the check again, rotate:

```go
token, s, err = m.Rotate(ctx, token, session.RotateInput{Reauthenticated: true}) // password again
token, s, err = m.Rotate(ctx, token, session.RotateInput{MFA: true})             // second factor again
```

`Reauthenticated` sets `AuthAt` and starts a new absolute lifetime. A
limited session never passes `RequireRecent`.

A password check never replaces a second factor: when an action needs
the second factor, only a second-factor check satisfies it.

## Order of checks at sign-in

1. Throttle by account and by client address before checking anything.
2. Check the password; for unknown accounts run a dummy check of the same
   cost, so timing does not reveal which accounts exist.
3. Create a limited session when a second factor is needed, a full one
   otherwise.
4. Throttle second-factor attempts per session and per account; after
   success, rotate with `MFA: true`.
5. Redirect through `SafeRedirect`.

Steps 1, 2 and 4 belong to other modules or the application; this
module provides steps 3 and 5 and the session state between them.
