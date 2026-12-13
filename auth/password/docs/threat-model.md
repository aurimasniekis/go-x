---
title: Threat model
weight: 30
summary: "What auth/password protects against (offline guessing, timing and enumeration, resource exhaustion, leaks through errors) and what remains the application's job."
---

This page states what the module is designed to defend against, and what
it leaves to the application. Read it before relying on the module for a
login system.

## Protected

**Offline guessing after a database leak.** Passwords are stored only as
Argon2id keys with a 16-byte random salt per hash and memory-hard
parameters (64 MiB, 3 passes by default). An attacker with the table must
pay that cost for every guess against every user; identical passwords give
different hashes.

**Timing of the comparison.** The derived key is compared with
`crypto/subtle.ConstantTimeCompare`, so the response time does not reveal
how many bytes of a guess matched.

**Account enumeration through timing**, when the application calls
`VerifyDummy` for unknown accounts. The dummy path normalizes the
password, waits for a slot and runs one Argon2id computation with the
current parameters, like a failed `Verify`; a test checks that both use
the same parameters, salt length and input. Residual differences: the
application's own lookups, and accounts whose hash still uses older
parameters (until they are rehashed on login).

**Resource exhaustion.** Passwords over the maximum (1024 bytes after
normalization, 4096 bytes before) are rejected before any expensive work.
Stored hashes are length-limited and their parameters bounded, so a
tampered row cannot request more than 1 GiB or 64 passes. The concurrency
cap bounds peak memory to about `concurrency × Memory`, and waiting
callers leave when their context ends.

**Leaks through errors and logs.** No error contains the password or the
stored hash; they name only the rule that failed (for example "shorter
than 12 characters"). The module does not log. Normalized password bytes
are cleared after use, as far as Go allows.

**Ambiguous input.** NFKC normalization makes equivalent spellings
(composed and decomposed accents, full-width forms, ligatures) the same
password, so a user is not locked out by a different keyboard or input
method. NUL bytes and invalid UTF-8 are rejected rather than passed to
code that might treat them differently. New passwords may not contain
unassigned Unicode code points: NFKC leaves them unchanged, but a later
Unicode version can assign them and change how they normalize, which
would make a stored hash stop matching. `Verify` does not apply this
check, so passwords stored earlier keep working. The PHC parser accepts only the
canonical form it writes, which a fuzz test checks.

## Not protected: the application's job

- **Online guessing.** The module does not count failures. Throttle login
  attempts per account and per client address (IPv6 per /64) before
  calling `Verify`, and show the same message for every failure.
- **Weak and breached passwords.** There is only a length policy. Check
  new passwords against a breached-password list if you need to.
- **Transport and storage.** Passwords must arrive over TLS, never be
  logged by request middleware, and the hash column must not be readable
  by anything that does not need it.
- **Memory disclosure.** Go strings cannot be wiped; the caller's
  password string and the Argon2 working memory stay in the heap until the
  garbage collector reuses them. A process memory dump can expose recent
  passwords.
- **Lost updates when rehashing.** Replacing a hash after login is a
  compare-and-swap the application must do in its store (see
  [the login guide](login.md)); an unconditional update can restore an old
  password.
- **Second factors, sessions, recovery.** Other modules and the
  application handle them.
- **A pepper.** The module has no server-side secret mixed into the hash.
  If you need one, protect the stored hashes at rest with an encryption
  key kept outside the database instead.
