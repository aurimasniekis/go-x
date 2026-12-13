package password

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"fmt"
	"io"
	"strings"
	"sync"
	"unicode"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
	"golang.org/x/text/unicode/norm"
)

// Defaults of a [Hasher] whose option is not set.
const (
	// DefaultMinLength is the default minimum password length in
	// characters (Unicode code points after NFKC normalization).
	DefaultMinLength = 12
	// DefaultMaxBytes is the default maximum password length in bytes of
	// UTF-8, after NFKC normalization.
	DefaultMaxBytes = 1024
	// DefaultConcurrency is the default number of Argon2 computations a
	// [Hasher] runs at the same time.
	DefaultConcurrency = 2
)

// preNormalizeFactor bounds the raw input to this many times the maximum
// before normalization, so a huge input cannot make NFKC do unbounded work.
const preNormalizeFactor = 4

// deriveFunc computes an Argon2id key. Tests replace it to observe and
// block computations.
type deriveFunc func(pw, salt []byte, p Params) []byte

// argon2Derive is the real Argon2id key derivation.
func argon2Derive(pw, salt []byte, p Params) []byte {
	return argon2.IDKey(pw, salt, p.Time, p.Memory, p.Threads, p.KeyLen)
}

// Hasher hashes and verifies passwords with Argon2id. It normalizes every
// password with [Hasher.Normalize] first and runs at most a fixed number
// of Argon2 computations at a time; callers beyond that wait for a slot
// or for their context to end.
//
// The zero Hasher is ready to use with [DefaultParams],
// [DefaultMinLength], [DefaultMaxBytes], [DefaultConcurrency] and
// crypto/rand. A Hasher is safe for concurrent use and must not be copied
// after first use; share one per process (the concurrency cap is per
// Hasher).
type Hasher struct {
	params      Params
	maxStored   Params // zero fields mean the package maximum
	minLength   int
	maxBytes    int
	concurrency int
	rand        io.Reader
	derive      deriveFunc

	once sync.Once
	sem  chan struct{}
}

// Option configures a [Hasher] in [New].
type Option func(*Hasher) error

// WithParams sets the Argon2id parameters new hashes are made with and
// that [Hasher.Verify] compares stored hashes against. Default:
// [DefaultParams]. [New] returns an error wrapping [ErrInvalidConfig]
// when p fails [Params.Validate].
func WithParams(p Params) Option {
	return func(h *Hasher) error {
		if err := p.Validate(); err != nil {
			return err
		}
		h.params = p
		return nil
	}
}

// WithMaxStoredParams lowers the largest Argon2id parameters that
// [Hasher.Verify] accepts in a stored hash, so a host with little memory
// refuses a hash that would need more than it can spare. Only Memory
// (KiB), Time and Threads of limits are used; a zero field keeps the package
// maximum ([MaxMemory], [MaxTime], [MaxThreads]). Default: the package
// maximums, so a hash is accepted whatever its cost up to 1 GiB, 64
// passes and 64 lanes.
//
// A stored hash above a limit makes Verify return an error wrapping
// [ErrUnsupportedHash] before any memory is allocated. The limits apply to
// stored hashes only; keep them at or above the Hasher's own [Params], or
// the hashes it makes would not verify: [New] returns an error wrapping
// [ErrInvalidConfig] in that case, or when a field is above its package
// maximum or below the minimum of 1 (Memory: 8 × Threads of limits).
func WithMaxStoredParams(limits Params) Option {
	return func(h *Hasher) error {
		h.maxStored = Params{Memory: limits.Memory, Time: limits.Time, Threads: limits.Threads}
		return nil
	}
}

// storedLimits returns the effective limits for stored hashes.
func (h *Hasher) storedLimits() Params {
	l := h.maxStored
	if l.Memory == 0 {
		l.Memory = MaxMemory
	}
	if l.Time == 0 {
		l.Time = MaxTime
	}
	if l.Threads == 0 {
		l.Threads = MaxThreads
	}
	return l
}

// checkStored reports why p exceeds the stored-hash limits, or "".
func (h *Hasher) checkStored(p Params) string {
	l := h.storedLimits()
	switch {
	case p.Memory > l.Memory:
		return fmt.Sprintf("memory %d KiB above the accepted %d", p.Memory, l.Memory)
	case p.Time > l.Time:
		return fmt.Sprintf("time %d above the accepted %d", p.Time, l.Time)
	case p.Threads > l.Threads:
		return fmt.Sprintf("threads %d above the accepted %d", p.Threads, l.Threads)
	}
	return ""
}

// WithMinLength sets the minimum length of a new password in characters
// (Unicode code points after NFKC normalization), checked by
// [Hasher.Normalize] and [Hasher.Hash] but not by [Hasher.Verify].
// Default: [DefaultMinLength]. n must be at least 1.
func WithMinLength(n int) Option {
	return func(h *Hasher) error {
		if n < 1 {
			return fmt.Errorf("%w: minimum length %d is less than 1", ErrInvalidConfig, n)
		}
		h.minLength = n
		return nil
	}
}

// WithMaxBytes sets the maximum password length in bytes of UTF-8 after
// NFKC normalization; raw input longer than four times n is rejected
// before normalization. Longer passwords are rejected, never truncated.
// Default: [DefaultMaxBytes]. n must be at least 1.
func WithMaxBytes(n int) Option {
	return func(h *Hasher) error {
		if n < 1 {
			return fmt.Errorf("%w: maximum length %d is less than 1", ErrInvalidConfig, n)
		}
		h.maxBytes = n
		return nil
	}
}

// WithConcurrency sets how many Argon2 computations the Hasher runs at
// the same time. Peak memory is about n × Params.Memory. Default:
// [DefaultConcurrency]. n must be at least 1.
func WithConcurrency(n int) Option {
	return func(h *Hasher) error {
		if n < 1 {
			return fmt.Errorf("%w: concurrency %d is less than 1", ErrInvalidConfig, n)
		}
		h.concurrency = n
		return nil
	}
}

// WithRand sets the source of salts. Default: crypto/rand. Use it only to
// make tests deterministic; r must not be nil.
func WithRand(r io.Reader) Option {
	return func(h *Hasher) error {
		if r == nil {
			return fmt.Errorf("%w: nil random source", ErrInvalidConfig)
		}
		h.rand = r
		return nil
	}
}

// New returns a Hasher configured by opts; unset options keep the
// defaults of the zero Hasher. It returns an error wrapping
// [ErrInvalidConfig] when an option is out of range or the minimum length
// can never fit in the maximum.
func New(opts ...Option) (*Hasher, error) {
	h := &Hasher{}
	for _, opt := range opts {
		if err := opt(h); err != nil {
			return nil, err
		}
	}
	if h.minLen() > h.maxLen() {
		return nil, fmt.Errorf("%w: minimum length %d exceeds maximum %d bytes", ErrInvalidConfig, h.minLen(), h.maxLen())
	}
	l := h.storedLimits()
	switch {
	case l.Memory > MaxMemory || l.Time > MaxTime || l.Threads > MaxThreads:
		return nil, fmt.Errorf("%w: stored-hash limits %d KiB, %d passes, %d lanes exceed the package maximums", ErrInvalidConfig, l.Memory, l.Time, l.Threads)
	case h.maxStored.Threads != 0 && l.Memory < 8*uint32(l.Threads):
		return nil, fmt.Errorf("%w: stored-hash memory limit %d KiB is below 8 × %d lanes", ErrInvalidConfig, l.Memory, l.Threads)
	}
	if reason := h.checkStored(h.Params()); reason != "" {
		return nil, fmt.Errorf("%w: the hasher's own parameters exceed the stored-hash limits: %s", ErrInvalidConfig, reason)
	}
	return h, nil
}

// Params returns the parameters new hashes are made with.
func (h *Hasher) Params() Params {
	if h.params == (Params{}) {
		return DefaultParams()
	}
	return h.params
}

func (h *Hasher) minLen() int {
	if h.minLength == 0 {
		return DefaultMinLength
	}
	return h.minLength
}

func (h *Hasher) maxLen() int {
	if h.maxBytes == 0 {
		return DefaultMaxBytes
	}
	return h.maxBytes
}

func (h *Hasher) random() io.Reader {
	if h.rand == nil {
		return rand.Reader
	}
	return h.rand
}

func (h *Hasher) semaphore() chan struct{} {
	h.once.Do(func() {
		n := h.concurrency
		if n == 0 {
			n = DefaultConcurrency
		}
		h.sem = make(chan struct{}, n)
	})
	return h.sem
}

// Normalize returns the bytes a password is hashed as: its NFKC
// normalization, so that the same password typed as composed or
// decomposed characters, or as full-width forms, hashes the same.
//
// It returns an error wrapping [ErrInvalidCharacters] for invalid UTF-8, a
// NUL byte or an unassigned Unicode code point (NFKC leaves those
// unchanged, and a later Unicode version could change how they
// normalize, breaking stored hashes; [Hasher.Verify] does not apply
// this check), a [*TooLongError] when pw is longer than four times the
// maximum before normalization or longer than the maximum after it, and a
// [*TooShortError] when the result has fewer characters than the minimum.
// It never truncates. There are no composition rules: any other
// character, spaces included, is allowed.
//
// Hash calls Normalize, so use it directly only to check a new password
// before doing anything else with it. The caller may clear the returned
// slice when done.
func (h *Hasher) Normalize(pw string) ([]byte, error) {
	return h.normalize(pw, true)
}

func (h *Hasher) normalize(pw string, enforceMin bool) ([]byte, error) {
	maxBytes := h.maxLen()
	if len(pw) > preNormalizeFactor*maxBytes {
		return nil, &TooLongError{Max: maxBytes}
	}
	if !utf8.ValidString(pw) {
		return nil, fmt.Errorf("%w: not valid UTF-8", ErrInvalidCharacters)
	}
	if strings.IndexByte(pw, 0) >= 0 {
		return nil, fmt.Errorf("%w: contains a NUL byte", ErrInvalidCharacters)
	}
	if enforceMin {
		// Only new passwords: Verify must keep accepting whatever was
		// stored before.
		for _, r := range pw {
			if !assigned(r) {
				return nil, fmt.Errorf("%w: unassigned code point U+%04X", ErrInvalidCharacters, r)
			}
		}
	}
	b := norm.NFKC.AppendString(nil, pw)
	if len(b) > maxBytes {
		clear(b)
		return nil, &TooLongError{Max: maxBytes}
	}
	if enforceMin {
		if minLen := h.minLen(); utf8.RuneCount(b) < minLen {
			clear(b)
			return nil, &TooShortError{Min: minLen}
		}
	}
	return b, nil
}

// assigned reports whether r has a general category in the Unicode tables
// of the Go toolchain. NFKC passes unassigned code points through
// unchanged, and a later Unicode version may assign them and change how
// they normalize, which would silently change the hash of a stored
// password; new passwords therefore may not contain them.
func assigned(r rune) bool {
	return unicode.In(r, unicode.L, unicode.M, unicode.N, unicode.P, unicode.S, unicode.Z, unicode.Cc, unicode.Cf, unicode.Co)
}

// Hash normalizes pw (see [Hasher.Normalize]) and returns its Argon2id
// hash with a fresh random salt as a PHC string, for example
// "$argon2id$v=19$m=65536,t=3,p=2$<salt>$<key>".
//
// It waits for a free slot when the concurrency cap is reached. It returns
// the errors of Normalize, an error wrapping ctx.Err() when ctx ends
// before the computation starts (a started computation runs to the end),
// or an error wrapping the random source's error.
func (h *Hasher) Hash(ctx context.Context, pw string) (string, error) {
	b, err := h.normalize(pw, true)
	if err != nil {
		return "", err
	}
	defer clear(b)
	p := h.Params()
	salt := make([]byte, p.SaltLen)
	if _, err := io.ReadFull(h.random(), salt); err != nil {
		return "", fmt.Errorf("password: read salt: %w", err)
	}
	key, err := h.compute(ctx, b, salt, p)
	if err != nil {
		return "", err
	}
	return encode(p, salt, key), nil
}

// Verify reports whether pw matches the stored PHC string phc, comparing
// the keys in constant time. When it matches, needsRehash reports whether
// phc was made with other parameters than [Hasher.Params]; the caller
// should then hash pw again and replace the stored value, but only if the
// stored value is still phc (compare-and-swap; see the module's guides).
//
// The minimum length is not checked, so raising it does not lock out
// existing users. Verify returns ok false and an error wrapping
// [ErrMalformedHash] or [ErrUnsupportedHash] for a bad stored string,
// [ErrUnsupportedHash] also for parameters above [WithMaxStoredParams],
// [ErrTooLong] or [ErrInvalidCharacters] for a password that could never
// have been hashed, or ctx.Err() when ctx ends before the computation
// starts. Treat every error as a failed login; ErrMalformedHash also
// points at corrupt data worth logging (the error never contains phc or
// pw).
//
// For a user that does not exist, call [Hasher.VerifyDummy] instead so
// that both cases take the same time.
func (h *Hasher) Verify(ctx context.Context, phc, pw string) (ok, needsRehash bool, err error) {
	p, salt, want, err := decode(phc)
	if err != nil {
		return false, false, err
	}
	if reason := h.checkStored(p); reason != "" {
		return false, false, fmt.Errorf("%w: %s", ErrUnsupportedHash, reason)
	}
	b, err := h.normalize(pw, false)
	if err != nil {
		return false, false, err
	}
	defer clear(b)
	got, err := h.compute(ctx, b, salt, p)
	if err != nil {
		return false, false, err
	}
	if subtle.ConstantTimeCompare(got, want) != 1 {
		return false, false, nil
	}
	return true, p != h.Params(), nil
}

// VerifyDummy does the work of a failed [Hasher.Verify] against a hash
// made with the current [Hasher.Params]: the same normalization, a wait
// for a slot and one Argon2id computation, whose result is discarded.
// Call it when the account being logged into does not exist, so that the
// response time does not reveal whether it does. It returns when the work
// is done or ctx ends before the computation starts.
//
// Timing is equal only against accounts whose stored hash uses the
// current parameters; rehashing on login (see Verify) converges them.
func (h *Hasher) VerifyDummy(ctx context.Context, pw string) {
	b, err := h.normalize(pw, false)
	if err != nil {
		return
	}
	defer clear(b)
	p := h.Params()
	got, err := h.compute(ctx, b, make([]byte, p.SaltLen), p)
	if err != nil {
		return
	}
	_ = subtle.ConstantTimeCompare(got, make([]byte, p.KeyLen))
}

// compute runs one key derivation once a slot is free.
func (h *Hasher) compute(ctx context.Context, pw, salt []byte, p Params) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("password: %w", err)
	}
	sem := h.semaphore()
	select {
	case sem <- struct{}{}:
	case <-ctx.Done():
		return nil, fmt.Errorf("password: wait for a hashing slot: %w", ctx.Err())
	}
	defer func() { <-sem }()
	derive := h.derive
	if derive == nil {
		derive = argon2Derive
	}
	return derive(pw, salt, p), nil
}
