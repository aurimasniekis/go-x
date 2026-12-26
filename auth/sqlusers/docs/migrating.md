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

- Check that there is a usable administrator: an enabled account with the
  admin role and a password or an identity.
- Usernames are compared ignoring ASCII case and new ones are limited to a-z,
  0-9, dot, dash and underscore, 2 to 64 characters. Older names outside that
  keep working for sign-in; rename them when convenient.
- Grants in other domains, and grants of subjects that are not accounts (API
  tokens, for example), are not roles of accounts: keep loading them
  yourself with a `rbac.GrantLoader` that adds them to `Store.LoadGrants`.
