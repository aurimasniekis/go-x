---
title: Second factors and step-up
weight: 20
summary: "Use limited sessions while a second factor is pending, rotate on every privilege change, and require and record a recent password or second factor before sensitive actions."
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

When the second factor is right, **rotate** the session. This is the only
way: `Manager.Reauthenticate` refuses to record a second factor on a
limited session (`ErrRotateRequired`).

```go
token, s, err = m.Rotate(ctx, token, session.RotateInput{MFA: true})
if err != nil {
    return err
}
http.SetCookie(w, cookie.New(token))
```

`Rotate` creates a new session with a new token, ID and CSRF secret and
revokes the old one, so a token that leaked or was planted before the
second factor is worthless after it. With `MFA: true` the new session
has `MFAAt` set and `Limited` cleared. If the user passed both factors in
one step (for example a federated sign-in that asserts MFA), create the
session with `MFA: true` instead.

Rotate on every other privilege change too: a role change, switching to
an administrator mode, linking an identity.

The new session is stored before the old one is revoked. A
`RevokeUser` of all sessions that runs at the same time, for a password
reset in another request, therefore ends the rotating session too:
`Rotate` returns `ErrUnauthorized`, or the token it returns is already
revoked. (Some databases have a narrow gap, see
[rotation and revocation](storage.md#rotation-and-revocation).) Of two
rotations of one token at once, at most one succeeds.

Two calls are weaker against a rotation:

- `Revoke` or `RevokeID` of the old session, such as "sign out this
  device", ends the rotation only if it gets there before `Rotate`
  revokes the old session. After that it returns no error
  (`RevokeIDReport` returns false) and the new session stays live. End it
  by its own ID, or use `RevokeUser`.
- `RevokeUser` with an `exceptID`, "sign out my other devices", while
  the kept session rotates can leave the user with no session, and
  `Rotate` may still return a token without an error. The next request
  is refused and the user signs in again.

On any error other than `ErrUnauthorized` there is no new token and the
old session normally stays as it was. After a second factor that is fine:
the session is still limited. Answer with a server error, keep the cookie
and let the user retry. A request whose old session turns out to be gone
gets `ErrUnauthorized` the next time.

### When the change is on the account

A new password or role is stored with the account, not in the session. If
`Rotate` then fails, the old token, and any stolen copy of it, stays
valid *with* the change. End the user's sessions, also when the request
was canceled, and have the user sign in again:

```go
token, s, err = m.Rotate(ctx, token, session.RotateInput{Reauthenticated: true})
if err != nil {
    _, revokeErr := m.RevokeUser(context.WithoutCancel(ctx), userID, "", "rotate_failed")
    return errors.Join(err, revokeErr)
}
```

Do this after `ErrUnauthorized` too: someone else holding the token may
have rotated it first, and only `RevokeUser` ends what they got.

## Requests in flight during a rotation

A browser can have several requests running when the session rotates:
another tab, a background fetch, an image. A request that left with the
old cookie just before `Rotate` is refused afterwards, because the old
session is revoked. Its response can also arrive **after** the response
that set the new cookie. If it cleared the cookie, the browser would drop
the new one and the user would be signed out.

So `Manager.Middleware` does not clear the cookie of a session revoked
with `ReasonRotated`. That request is still refused: it reaches the
handler without a session, and the next one carries the new cookie. In
your own code:

- Do not send `cookie.Clear()` just because a request has no session, or
  because `Rotate` or `Authenticate` returned `ErrUnauthorized`: a
  concurrent request may have rotated the token. Clear it when the user
  signs out.
- If you replace a session yourself, such as revoking the old one at
  sign-in, revoke it with `session.ReasonRotated`.
- A script that gets a "not signed in" answer around a step-up should
  retry once before it sends the user to the sign-in page.

The reason is read from the revoked row. Once `Purge` has deleted that
row, the old token is merely unknown and the middleware clears the cookie
again. `WithRetention` keeps rows longer. To never clear the cookie of a
refused session, set `KeepRefusedCookie` in the middleware
configuration; dead tokens are then sent until the cookie is replaced,
cleared at sign-out or expires.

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
passes the check again, record it on the session:

```go
s, err = m.Reauthenticate(ctx, token, session.ReauthInput{Reauthenticated: true}) // password again
s, err = m.Reauthenticate(ctx, token, session.ReauthInput{MFA: true})             // second factor again
```

A limited session never passes `RequireRecent`.

A password check never replaces a second factor: when an action needs
the second factor, only a second-factor check satisfies it.

## Confirming in place or rotating

`Reauthenticate` changes `AuthAt` and `MFAAt` of the existing session. The
token, the session ID and the CSRF secret stay, so there is no new cookie,
and other tabs, their CSRF tokens, open streams and anything that stored
the session ID keep working. It does not extend the absolute lifetime and
does not clear `Limited`. Use the returned session: the one in the request
context still has the old times.

`Rotate` is still the right call when the session's **privilege** changes:

| Event | Call |
| ----- | ---- |
| Password or second factor confirmed again | `Reauthenticate` |
| Second factor of a limited session passed | `Rotate` with `MFA: true` (required) |
| Role change, administrator mode, identity linked | `Rotate` |
| The absolute lifetime should start again | `Rotate` with `Reauthenticated: true` |

To record the confirmation together with other writes, such as using up a
recovery code, use `ReauthenticateTx` (see
[sessions in your transaction](transactions.md)). The store must implement
`session.ReauthStore`, otherwise the call returns
`ErrReauthUnsupported`.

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
