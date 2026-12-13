---
title: Digests and key rotation
weight: 30
summary: "How tokens are digested for lookup, when to use a keyed HMAC, and how to rotate its key without invalidating tokens."
---

A store never sees a raw token. On issue the manager stores
`Hasher.Digest(raw)`; on authentication it looks up each digest from
`Hasher.Digests(raw)` until one is found.

## Why a fast hash is enough

Passwords need slow hashes because people choose guessable ones. A token
is 256 bits from `crypto/rand`: there is nothing to guess, so a single
SHA-256 is as safe as any slow hash and costs microseconds per request.

## Unkeyed or keyed

| Hasher | Digest | A leaked table lets an attacker... |
| ------ | ------ | ------------------------------------- |
| `NewSHA256(domain)` (default) | 32 bytes | ...nothing practical: digests cannot be reversed |
| `NewHMAC(domain, keys...)` | 1 version byte + 32 bytes | ...nothing even with a token list to test against, without the key |

Use `NewHMAC` when you can keep a server secret (a secret manager or an
environment variable injected at deploy time). It also protects against
an attacker who can write to the table: without the key they cannot
compute the digest of a token they made up.

The domain separates token kinds that share a store, and the manager's
default uses the format's prefix. Use the prefix with `NewHMAC` too:

```go
h, err := token.NewHMAC(apiTokens.Prefix(), token.HMACKey{Version: 1, Secret: key})
```

Secrets must be at least 32 random bytes. Generate them with
`openssl rand -base64 32` or similar, never by hand.

## Rotating the key

Each digest starts with the version of the key that made it. To rotate:

1. Generate a key with a new version and deploy it first, keeping the old
   one after it: `NewHMAC(domain, newKey, oldKey)`. New tokens are
   digested with the new key; old tokens are still found with the old
   one.
2. Wait until no live token uses the old key. Count them:

   ```sql
   SELECT count(*) FROM api_tokens
   WHERE get_byte(digest, 0) = 1 AND revoked_at IS NULL
     AND (expires_at IS NULL OR expires_at > now());
   ```

   Tokens that never expire keep the old key alive; ask their owners to
   replace them, or revoke them.
3. Remove the old key from the configuration.

A lookup tries the keys in order, so each extra key costs one more
digest and one more index lookup for unknown tokens only. Keep the list
short.

If a key leaks, an attacker with the table can check guesses offline but
still cannot recover tokens. Rotate anyway, and revoke tokens issued under
it if the table may have been written to.

## Changing hashers

Switching from `NewSHA256` to `NewHMAC` changes every digest, so
existing tokens stop working. To migrate, implement a `Hasher` whose
`Digests` returns the HMAC digest first and the SHA-256 digest second,
and drop the second once the old tokens have expired.
