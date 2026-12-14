---
title: Throttling logins
weight: 20
summary: "Use the persistent exponential backoff for passwords and codes: the schedule, which keys to throttle, recording each attempt before the check, and when to reset."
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

An attempt is refused if any key is blocked, with the longest wait.
Use the same keys for unknown accounts as for known ones, so the
responses do not reveal which accounts exist.

## Attempt, check, resolve

```go
func (s *Server) login(ctx context.Context, name, password, addr string) error {
    acct := "acct:" + normalize(name)
    attempt, err := s.throttle.Attempt(ctx, acct, "ip:"+ratelimit.IPKey(addr))
    if err != nil {
        return err // the attempt is refused: fail closed
    }
    if !attempt.Allowed {
        return &TooManyAttemptsError{RetryAfter: attempt.RetryAfter}
    }
    // Resolve the attempt even if the client goes away.
    rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
    defer cancel()
    if !s.passwordMatches(ctx, name, password) {
        if err := attempt.Fail(rctx); err != nil {
            return err
        }
        return ErrWrongCredentials
    }
    return attempt.Succeed(rctx, acct)
}
```

- **Record before the check.** `Attempt` records the attempt as pending
  under every key before the credential is checked, and a pending attempt
  counts as a failure for everyone else. The store also counts every
  attempt ever started (`Started`, which withdrawing or resolving never
  lowers), so an attempt knows whether another one started between its
  read and its write, even if a third was withdrawn in the meantime. If
  one did and the key is now in a delay, it withdraws its own and refuses.
  So a hundred parallel guesses, on one instance or spread over many, get
  no more tries than a hundred sequential ones: at most the free failures
  plus one on a fresh key, and one per delay after that. This holds for
  the network key too, when each guess targets a different account. The
  one gap is a reset of the key (a real successful login) in the window
  between an attempt's read and its write, followed by exactly as many
  other attempts as the counter had read: the counter then lines up again
  and the check cannot tell.
- **Refuse without checking.** While a key is blocked, `Attempt` refuses
  without recording anything and the credential must not be checked, or a
  blocked attacker still learns whether a guess was right.
- **Resolve every allowed attempt.** `Fail` turns the pending attempt
  into a failure; `Succeed` withdraws it, so a success does not count
  against the network key, and resets the keys you name. An attempt that
  is never resolved (a crash, a canceled context) stays pending and counts
  as one failure at the time it started until the key decays: the safe
  direction, but resolve with a context that outlives the client's
  request, as above.
- **Reset only the account.** Never reset the network key on success: an
  attacker could log in to an account of their own between guesses and
  clear their network's failures.
- **Serializing is optional.** Parallel logins for one account are
  refused, not queued, while one is in progress beyond the free failures.
  To queue them within a process instead, hold `Locks` for the account
  around the whole sequence. This is an optimization only; correctness
  does not depend on it.

`Blocked` is the same check without recording anything, for showing a
warning or a CAPTCHA before the form is submitted. `Backoff.Fail` counts
a failure that was not checked through `Attempt`; do not call it after
an allowed `Attempt`, or the failure counts twice.

## In the request's transaction

To record failures in the SQL transaction the request already runs in, use
`FailTx`, `ResetTx`, `BlockedTx` and, on an attempt, `FailTx` and
`SucceedTx`. They take the transaction (a `Querier`) after `ctx` and need a
store that implements `TxStore` (see the storage guide); otherwise they
return `ErrTxUnsupported`. `Attempt` itself always writes outside the
transaction, because the pending mark must be visible to other requests
before the credential is checked.

```go
func recordFailure(ctx context.Context, tx *sql.Tx, throttle *ratelimit.Backoff, keys []string) error {
    return throttle.FailTx(ctx, tx, keys...)
}
```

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
