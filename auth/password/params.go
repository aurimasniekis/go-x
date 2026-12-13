package password

import "fmt"

// Bounds that [Params.Validate] enforces, both for the parameters a
// [Hasher] hashes with and for the parameters read from a stored hash. The
// upper bounds keep a tampered or corrupt stored hash from making
// [Hasher.Verify] allocate or compute without limit.
const (
	// MaxMemory is the largest Argon2 memory cost accepted, in KiB (1 GiB).
	MaxMemory = 1 << 20
	// MaxTime is the largest number of Argon2 passes accepted.
	MaxTime = 64
	// MaxThreads is the largest Argon2 parallelism accepted.
	MaxThreads = 64
	// MinKeyLen and MaxKeyLen bound the length of the derived key in bytes.
	MinKeyLen = 16
	// MaxKeyLen is the largest derived key length accepted, in bytes.
	MaxKeyLen = 64
	// MinSaltLen and MaxSaltLen bound the length of the salt in bytes.
	MinSaltLen = 8
	// MaxSaltLen is the largest salt length accepted, in bytes.
	MaxSaltLen = 64
)

// Params are Argon2id cost parameters. A stored PHC string carries the
// parameters it was made with, so hashes made with older parameters keep
// verifying after a change, and [Hasher.Verify] reports them as needing a
// rehash.
//
// The zero Params is not valid on its own; a [Hasher] whose parameters
// are unset uses [DefaultParams].
type Params struct {
	// Memory is the memory cost in KiB. It must be at least 8 × Threads
	// and at most [MaxMemory].
	Memory uint32
	// Time is the number of passes over the memory, 1 to [MaxTime].
	Time uint32
	// Threads is the degree of parallelism (lanes), 1 to [MaxThreads].
	Threads uint8
	// KeyLen is the length of the derived key in bytes, [MinKeyLen] to
	// [MaxKeyLen].
	KeyLen uint32
	// SaltLen is the length of the random salt in bytes, [MinSaltLen] to
	// [MaxSaltLen].
	SaltLen uint32
}

// DefaultParams returns the parameters a [Hasher] uses unless told
// otherwise: 64 MiB of memory, 3 passes, 2 lanes, a 32-byte key and a
// 16-byte salt. One hash takes roughly 50 to 150 ms on a current server
// core and 64 MiB of memory while it runs; with the default concurrency
// of 2 a [Hasher] needs at most 128 MiB.
func DefaultParams() Params {
	return Params{Memory: 64 * 1024, Time: 3, Threads: 2, KeyLen: 32, SaltLen: 16}
}

// OWASPMinimumParams returns the OWASP Password Storage Cheat Sheet's
// minimum Argon2id configuration: 46 MiB of memory, 1 pass, 1 lane, with
// a 32-byte key and a 16-byte salt. Use it only on hosts that cannot
// afford [DefaultParams]; it is cheaper for an attacker to guess against.
func OWASPMinimumParams() Params {
	return Params{Memory: 46 * 1024, Time: 1, Threads: 1, KeyLen: 32, SaltLen: 16}
}

// Validate reports whether p is within the bounds this package computes.
// It returns an error wrapping [ErrInvalidConfig] that names the first
// field out of range.
func (p Params) Validate() error {
	if reason := p.check(); reason != "" {
		return fmt.Errorf("%w: %s", ErrInvalidConfig, reason)
	}
	return nil
}

// check returns why p is out of bounds, or "" when it is not.
func (p Params) check() string {
	switch {
	case p.Threads < 1 || p.Threads > MaxThreads:
		return fmt.Sprintf("threads %d outside 1..%d", p.Threads, MaxThreads)
	case p.Memory < 8*uint32(p.Threads) || p.Memory > MaxMemory:
		return fmt.Sprintf("memory %d KiB outside %d..%d", p.Memory, 8*uint32(p.Threads), MaxMemory)
	case p.Time < 1 || p.Time > MaxTime:
		return fmt.Sprintf("time %d outside 1..%d", p.Time, MaxTime)
	case p.KeyLen < MinKeyLen || p.KeyLen > MaxKeyLen:
		return fmt.Sprintf("key length %d outside %d..%d", p.KeyLen, MinKeyLen, MaxKeyLen)
	case p.SaltLen < MinSaltLen || p.SaltLen > MaxSaltLen:
		return fmt.Sprintf("salt length %d outside %d..%d", p.SaltLen, MinSaltLen, MaxSaltLen)
	}
	return ""
}
