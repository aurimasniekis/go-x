---
title: Choose parameters
weight: 20
summary: "The default and low-memory Argon2id parameters, how memory, passes and concurrency add up, calibrating to a time budget, the accepted bounds and how to change parameters without breaking stored hashes."
---

Argon2id has three cost parameters: memory (`Params.Memory`, in KiB),
passes over that memory (`Params.Time`) and lanes (`Params.Threads`).
Memory is what makes guessing expensive on GPUs and ASICs, so spend your
budget on memory first and on passes second.

## Presets

| Preset | Memory | Passes | Lanes | When |
| ------ | ------ | ------ | ----- | ---- |
| `DefaultParams()` | 64 MiB | 3 | 2 | Servers; the zero `Hasher` uses it |
| `OWASPMinimumParams()` | 46 MiB | 1 | 1 | Hosts that cannot spare 64 MiB per hash |

Both use a 32-byte key and a 16-byte random salt. The second is the
minimum the OWASP Password Storage Cheat Sheet recommends for Argon2id; it
is a floor, not a target.

## Memory budget

Each running hash holds `Memory` KiB until it finishes. A Hasher runs at
most `WithConcurrency(n)` hashes at a time (default 2) and makes other
callers wait, so its peak is about `n × Memory`: 128 MiB with the
defaults. Size the host, or the container's memory limit, for that plus
the application. Raising the concurrency increases throughput only while
there are free CPU cores; past that, logins just queue longer.

Callers waiting for a slot give up when their context ends, so put a
deadline on login requests. A computation that has started runs to the
end.

## Calibrate to a time budget

`Calibrate` measures one hash with your base parameters and raises the
number of passes until a hash takes about the target time on this
machine:

```go
base := password.DefaultParams()           // memory and lanes fixed by your budget
p, err := password.Calibrate(ctx, 250*time.Millisecond, base)
if err != nil {
    return err
}
fmt.Printf("%+v\n", p)                     // store this in configuration
```

Run it once per hardware class, from a command or at deployment, and put
the result in configuration. Do not calibrate on every start: machines
that choose different parameters make each other's hashes look outdated,
and every login would rehash. Calibrate never lowers `Time` below the
base and never raises it above `MaxTime`.

## Changing parameters

Every PHC string carries the parameters it was made with, so you can
change `WithParams` at any time. Existing hashes keep verifying;
`Verify` reports them with `needsRehash` and the application replaces
them at the next successful login (see [the login guide](login.md)).
Users who do not log in keep their old hashes; to retire weak parameters
completely, expire those passwords and require a reset.

Until a user's hash is upgraded, a login to that account costs a different
amount of time than `VerifyDummy`, which always uses the current
parameters. Rehashing on login closes that gap over time.

## Bounds

`Params.Validate` and `New` reject parameters outside these bounds, and
`Verify` rejects stored hashes outside them with `ErrUnsupportedHash`,
so a tampered or corrupt row cannot make the server allocate gigabytes or
loop for minutes:

| Field | Minimum | Maximum |
| ----- | ------- | ------- |
| `Memory` (KiB) | 8 × `Threads` | `MaxMemory` (1 GiB) |
| `Time` | 1 | `MaxTime` (64) |
| `Threads` | 1 | `MaxThreads` (64) |
| `KeyLen` (bytes) | `MinKeyLen` (16) | `MaxKeyLen` (64) |
| `SaltLen` (bytes) | `MinSaltLen` (8) | `MaxSaltLen` (64) |

### Tightening the bounds for stored hashes

By default `Verify` accepts a stored hash costing up to the maximums
above. A host with little memory can lower them with
`WithMaxStoredParams`; a zero field keeps the maximum:

```go
h, err := password.New(
    password.WithMaxStoredParams(password.Params{Memory: 128 * 1024, Time: 8, Threads: 4}),
)
```

A stored hash above a limit fails with `ErrUnsupportedHash` before any
memory is allocated. `New` returns `ErrInvalidConfig` if the limits are
above the package maximums or below the hasher's own `WithParams`.

The lower bounds are those of Argon2 itself, so the module verifies old
or test hashes made with tiny parameters; never choose such parameters for
new hashes.
