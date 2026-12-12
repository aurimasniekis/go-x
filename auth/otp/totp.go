package otp

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1" //nolint:gosec // RFC 6238 TOTP with HMAC-SHA-1 is what authenticator apps implement; HMAC-SHA-1 is not affected by SHA-1 collisions.
	"crypto/subtle"
	"encoding/binary"
	"fmt"
	"io"
	"strconv"
	"time"
)

// Defaults used by a zero [TOTP] and its zero fields.
const (
	// DefaultDigits is the code length of a zero TOTP.
	DefaultDigits = 6
	// DefaultPeriod is the time step of a zero TOTP.
	DefaultPeriod = 30 * time.Second
	// DefaultSkew is the number of steps a zero TOTP accepts on each side of
	// the current one.
	DefaultSkew = 1
	// DefaultSecretSize is the secret length in bytes, 160 bits, that
	// [TOTP.NewSecret] generates for a zero TOTP.
	DefaultSecretSize = 20
	// MinSecretSize is the shortest secret, in bytes, that [TOTP.Verify]
	// accepts: 80 bits, the length older authenticators used. This is a
	// deliberate deviation from RFC 4226 section 4 requirement R6, which
	// asks for at least 128 bits (and recommends 160): it exists so secrets
	// enrolled by older systems keep working. [TOTP.NewSecret] never
	// generates fewer than 16 bytes.
	MinSecretSize = 10
	// MaxSkew is the largest [TOTP.Skew] accepted: three steps on each
	// side, a window of seven codes. Larger values panic.
	MaxSkew = 3
)

// TOTP computes and verifies RFC 6238 time-based one-time passwords with
// HMAC-SHA-1, the algorithm every common authenticator app supports.
//
// The zero value is ready to use: 6 digits, a 30-second period, one step
// of tolerance on each side ([DefaultSkew]) and 20-byte secrets. Each zero
// field takes its default on its own. A TOTP holds no state, so it is safe
// for concurrent use and cheap to copy; the replay guard is the lastStep
// value that callers persist (see [TOTP.Verify]).
//
// Invalid settings are programming errors: the methods panic when Digits
// is not 0 or 6 to 8, when Period is negative or not a whole number of
// seconds, when Skew is above [MaxSkew], or when SecretSize is between 1
// and 15.
type TOTP struct {
	// Digits is the code length, 6 to 8. Zero means [DefaultDigits].
	Digits int
	// Period is the time step, a positive whole number of seconds. Zero
	// means [DefaultPeriod].
	Period time.Duration
	// Skew is how many steps before and after the current one
	// [TOTP.Verify] also accepts, to tolerate clock drift and slow typing.
	// Zero means [DefaultSkew]; a negative value accepts the current step
	// only. Values above [MaxSkew] panic. Every extra step widens the window
	// an attacker can guess in, so keep it at 1 or below.
	Skew int
	// SecretSize is the length in bytes of secrets from [TOTP.NewSecret],
	// at least 16. Zero means [DefaultSecretSize].
	SecretSize int
}

func (t TOTP) digits() int {
	switch {
	case t.Digits == 0:
		return DefaultDigits
	case t.Digits < 6 || t.Digits > 8:
		panic("otp: TOTP.Digits must be 0 or 6 to 8, got " + strconv.Itoa(t.Digits))
	default:
		return t.Digits
	}
}

func (t TOTP) period() int64 {
	switch {
	case t.Period == 0:
		return int64(DefaultPeriod / time.Second)
	case t.Period < time.Second || t.Period%time.Second != 0:
		panic("otp: TOTP.Period must be 0 or a positive whole number of seconds, got " + t.Period.String())
	default:
		return int64(t.Period / time.Second)
	}
}

func (t TOTP) skew() int64 {
	switch {
	case t.Skew == 0:
		return DefaultSkew
	case t.Skew < 0:
		return 0
	case t.Skew > MaxSkew:
		panic("otp: TOTP.Skew must be at most " + strconv.Itoa(MaxSkew) + ", got " + strconv.Itoa(t.Skew))
	default:
		return int64(t.Skew)
	}
}

func (t TOTP) secretSize() int {
	switch {
	case t.SecretSize == 0:
		return DefaultSecretSize
	case t.SecretSize < 16:
		panic("otp: TOTP.SecretSize must be 0 or at least 16, got " + strconv.Itoa(t.SecretSize))
	default:
		return t.SecretSize
	}
}

// NewSecret returns a new random secret of SecretSize bytes (20 for a zero
// TOTP) read from r, or from [crypto/rand.Reader] when r is nil. Pass a
// fixed reader only in tests.
//
// The secret is a credential: seal it before storing it (for example with
// AES-GCM under a key kept outside the database) and never log it. Show it
// to the user once, as [TOTP.URI] in a QR code and as [EncodeSecret] for
// manual entry.
//
// NewSecret returns an error only when reading from r fails. It panics
// when SecretSize is invalid.
func (t TOTP) NewSecret(r io.Reader) ([]byte, error) {
	if r == nil {
		r = rand.Reader
	}

	secret := make([]byte, t.secretSize())
	if _, err := io.ReadFull(r, secret); err != nil {
		return nil, fmt.Errorf("otp: read random secret: %w", err)
	}

	return secret, nil
}

// Step returns the RFC 6238 time step that contains at: the number of
// whole periods since the Unix epoch. Times before the epoch give negative
// steps, which no code is accepted for.
//
// Step panics when Period is invalid.
func (t TOTP) Step(at time.Time) int64 {
	p := t.period()
	sec := at.Unix()

	step := sec / p
	if sec%p < 0 {
		step-- // floor, not truncation, before the epoch
	}

	return step
}

// Code returns the code for secret at the given step, zero-padded to
// Digits digits. Use [TOTP.Step] to turn a time into a step. Code is meant
// for tests and tooling; servers check codes with [TOTP.Verify].
//
// Code panics when Digits is invalid.
func (t TOTP) Code(secret []byte, step int64) string {
	return formatCode(hotp(secret, step), t.digits())
}

// hotp returns the RFC 4226 dynamically truncated 31-bit value for the
// counter step.
func hotp(secret []byte, step int64) uint32 {
	var msg [8]byte
	binary.BigEndian.PutUint64(msg[:], uint64(step)) // RFC 4226 counters are unsigned 64-bit

	mac := hmac.New(sha1.New, secret)
	mac.Write(msg[:])
	sum := mac.Sum(nil)

	off := sum[len(sum)-1] & 0x0f

	return binary.BigEndian.Uint32(sum[off:off+4]) & 0x7fffffff
}

func formatCode(v uint32, digits int) string {
	mod := uint32(1)
	for range digits {
		mod *= 10
	}

	buf := make([]byte, digits)
	v %= mod

	for i := digits - 1; i >= 0; i-- {
		buf[i] = byte('0' + v%10)
		v /= 10
	}

	return string(buf)
}

// Verify reports whether code is valid for secret at time at, and returns
// the step it matched. It accepts the steps from Step(at)-Skew to
// Step(at)+Skew that are greater than lastStep, so a code that was already
// used (or any older one) is rejected: that is the replay guard.
//
// Persist the returned step as the new lastStep when ok is true, and do it
// atomically, only if the stored value is still the lastStep you passed
// (compare-and-swap), so two concurrent requests with the same code cannot
// both succeed. Pass 0 for a secret that has never been used.
//
// Spaces in code are ignored, since authenticator apps display codes as
// "123 456". A code of the wrong length or with other characters, an empty
// secret or one shorter than [MinSecretSize] is rejected. Verify computes
// every step in the window and compares each in constant time, without
// stopping at the first match, so its timing does not reveal which step
// matched. When several steps match, the latest one wins.
//
// Verify panics when Digits, Period or Skew is invalid.
func (t TOTP) Verify(secret []byte, code string, at time.Time, lastStep int64) (step int64, ok bool) {
	return t.verify(secret, code, at, lastStep, hotp)
}

func (t TOTP) verify(secret []byte, code string, at time.Time, lastStep int64, gen func([]byte, int64) uint32) (int64, bool) {
	digits := t.digits()
	now := t.Step(at)
	skew := t.skew()

	got, valid := parseCode(code, digits)
	if !valid || len(secret) < MinSecretSize {
		return 0, false
	}

	var (
		matched int64
		found   int
	)

	for s := now - skew; s <= now+skew; s++ {
		want := []byte(formatCode(gen(secret, s), digits))
		eq := subtle.ConstantTimeCompare(want, got)

		// Steps are public (they come from the clock and lastStep); only
		// whether the code matched is secret, so the selection below is
		// branch-free in eq.
		if s < 0 || s <= lastStep {
			eq = 0
		}

		matched = selectInt64(eq, s, matched)
		found |= eq
	}

	if found == 0 {
		return 0, false
	}

	return matched, true
}

// selectInt64 returns x when v is 1 and y when v is 0, without branching.
func selectInt64(v int, x, y int64) int64 {
	mask := -int64(v)

	return (x & mask) | (y &^ mask)
}

// parseCode strips spaces from code and checks that the rest is exactly
// digits ASCII digits.
func parseCode(code string, digits int) ([]byte, bool) {
	if len(code) > 4*digits {
		return nil, false
	}

	out := make([]byte, 0, digits)

	for i := range len(code) {
		c := code[i]

		switch {
		case c == ' ':
		case c >= '0' && c <= '9':
			out = append(out, c)
		default:
			return nil, false
		}
	}

	return out, len(out) == digits
}
