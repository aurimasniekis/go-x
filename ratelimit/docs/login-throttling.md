---
title: Throttling logins
weight: 20
summary: "Use the persistent exponential backoff for passwords and codes: the schedule, which keys to throttle, the check-attempt-record sequence under a lock, and when to reset."
---

`Backoff` slows down credential guessing: passwords, TOTP and recovery
codes, anything where an attacker tries many values. Its state lives in a
`BackoffStore` (normally your database), so a restart or a second
instance does not hand out fresh attempts.

## The schedule

Each key may fail a few times for free. After that every failure blocks
the key, and each further failure doubles the block, up to a maximum:

| Failures | Blocked for (defaults) |
| -------- | ---------------------- |
| 1 to 3 | not blocked |
| 4 | 1 s |
| 5 | 2 s |
| 6 | 4 s |
| 10 | 1 min 4 s |
| 13 | 8 min 32 s |
| 14 and more | 15 min |

A key is forgotten 24 hours after its last failure, and never while it is
still blocked. Change the schedule with `WithFree`, `WithBaseDelay`,
`WithMaxDelay` and `WithDecay`; `Backoff.Delay(n)` returns the block
after the n-th failure.

At the maximum, an attacker gets one guess per key every 15 minutes, about
100 a day. Combined with a reasonable password policy that is far too
slow to matter, while a user who mistypes a few times barely notices.

## Which keys

Throttle each attempt under two keys:

- **the account** (`"acct:" + accountID`, or the normalized login name
  if the account may not exist): stops many guesses against one account
  from many addresses;
- **the network** (`"ip:" + ratelimit.IPKey(addr)`): stops one client
  from guessing across many accounts (password spraying).

`Blocked` is true if any key is blocked, and returns the longest wait.
Use the same keys for unknown accounts as for known ones, so the
responses do not reveal which accounts exist.

## Check, attempt, record

```go
func (s *Server) login(ctx context.Context, name, password, addr string) error {
    acct := "acct:" + normalize(name)
    keys := []string{acct, "ip:" + ratelimit.IPKey(addr)}

    unlock, err := s.locks.Lock(ctx, acct)
    if err != nil {
        return err
    }
    defer unlock()

    blocked, retryAfter, err := s.throttle.Blocked(ctx, keys...)
    if err != nil {
        return err // Blocked reports true on error: fail closed
    }
    if blocked {
        return &TooManyAttemptsError{RetryAfter: retryAfter}
    }
    if !s.passwordMatches(ctx, name, password) {
        if err := s.throttle.Fail(ctx, keys...); err != nil {
            return err
        }
        return ErrWrongCredentials
    }
    return s.throttle.Reset(ctx, acct)
}
```

- **Check first.** While a key is blocked, refuse without checking the
  credential, or a blocked attacker still learns whether a guess was
  right.
- **Lock per account.** Without the lock, a hundred parallel guesses all
  pass `Blocked` before the first failure is recorded. `Locks` makes
  check, attempt and record one step per account within a process.
  `Fail` itself never loses a count within a process; across instances
  see the storage guide.
- **Reset only the account.** Never reset the network key on success: an
  attacker could log in to an account of their own between guesses and
  clear their network's failures.

## MFA and recovery codes

Use a separate key namespace (`"totp:" + accountID`), so password
failures and code failures do not share a count, and consider a tighter
schedule: codes have far less entropy than passwords. A six-digit TOTP
code with `WithFree(3)` and the default delays gives an attacker about
100 guesses a day against a one-in-a-million chance each, roughly one
success in 30 years; accepting the adjacent time steps as well makes that
one in 10 years.

## Lockout of legitimate users

Anyone who knows an account's login name can keep it blocked by failing
on purpose, at most one failure per 15 minutes per network. The delay is
bounded, so the account is never locked for long, and users who are
blocked can still use other recovery paths you offer. If this matters for
your application, raise `WithFree` for the account key with a separate
`Backoff`, or rely on the network key and a second factor.
