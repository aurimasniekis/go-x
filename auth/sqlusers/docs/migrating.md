---
title: Moving from your own tables
weight: 30
summary: Copy accounts, identities, recovery codes and roles into the module's tables.
---

**Keep the user IDs.** auth/webapi binds a sealed TOTP secret to the user ID,
and sessions, tokens and your own rows refer to it. IDs are opaque text here:
they do not have to start with `usr_`.

The statements below start from the tables of the
[authwebapp example](../../../examples/authwebapp/README.md) kind: `users`,
`identities`, `recovery_codes` and `grants`. Adjust the names and columns to
yours. Create the new tables with `Install`, then run the copy once, in one
transaction, with the service stopped. Times are Unix milliseconds. If your
tables already use the module's names, rename them first, or give the module
other names with `WithTables`.

```sql
INSERT INTO auth_users (id, username, display_name, password_hash,
    totp_secret, totp_enabled, totp_last_step, created_at, updated_at)
SELECT id, lower(username), display_name, password_hash,
    totp_secret, totp_enabled, totp_last_step, created_at, created_at
FROM users;

INSERT INTO auth_user_roles (user_id, role)
SELECT DISTINCT subject, role FROM grants
WHERE domain = 'app' AND subject IN (SELECT id FROM users);

INSERT INTO auth_user_identities (issuer, subject, user_id, created_at)
SELECT issuer, subject, user_id, created_at FROM identities;

INSERT INTO auth_user_recovery_codes (id, user_id, digest, used_at)
SELECT 'urc_' || id, user_id, digest, used_at FROM recovery_codes;
```

Then:

- The grants above are those of the domain `app`, and the module gives its
  grants in [one domain](wiring.md). Pass `sqlusers.WithDomain("app")` to the
  store and `Domain: "app"` in the `Policy`, with your domain's name. Without
  them the grants are global, so an administrator of `app` becomes one of every
  domain.
- **Disabled accounts:** if your table has such a flag, fill `disabled_at`
  (Unix milliseconds, 0 = enabled), or the copy enables every one of them. For
  a column `users.disabled` that is 0 or 1, run in the same transaction:
  `UPDATE auth_users SET disabled_at = created_at WHERE id IN (SELECT id FROM users WHERE disabled = 1);`
- E-mail addresses start unverified. If you keep addresses and know which are
  verified, copy them to `email` and the time to `email_verified_at`, trimmed
  and with a lower-case domain.
- Check that there is a usable administrator: an enabled account with the
  admin role and a password or an identity.
- Usernames are compared ignoring ASCII case and new ones are limited to a-z,
  0-9, dot, dash and underscore, 2 to 64 characters. Older names outside that
  keep working for sign-in; rename them when convenient.
- Grants in other domains, and grants of subjects that are not accounts (API
  tokens, for example), are not roles of accounts: keep loading them
  yourself with a `rbac.GrantLoader` that adds them to `Store.LoadGrants`.
