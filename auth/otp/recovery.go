package otp

import (
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/binary"
	"fmt"
	"io"
	"strconv"
)

// Defaults used by a zero [RecoveryCodes] and its zero fields.
const (
	// DefaultRecoveryCount is how many codes a zero RecoveryCodes generates.
	DefaultRecoveryCount = 10
	// DefaultRecoveryLength is the number of symbols per code: 16 symbols
	// of 5 bits each, 80 bits.
	DefaultRecoveryLength = 16
	// DefaultRecoveryGroup is the number of symbols between hyphens in the
	// display form.
	DefaultRecoveryGroup = 4
	// MinRecoveryLength is the shortest allowed code, in symbols (80 bits).
	MinRecoveryLength = 16
	// MaxRecoveryLength is the longest allowed code, in symbols.
	// [MatchRecovery] rejects longer normalized input without digesting it.
	MaxRecoveryLength = 64
)

// recoveryAlphabet is Crockford's base32 alphabet in lower case: digits and
// letters without i, l, o and u, so codes avoid look-alike characters. 32
// symbols, so a random byte masked to 5 bits picks each one with equal
// probability.
const recoveryAlphabet = "0123456789abcdefghjkmnpqrstvwxyz"

// RecoveryCodes generates single-use recovery codes, the fallback second
// factor for users who lose their authenticator.
//
// The zero value generates 10 codes of 16 symbols (80 bits each) shown in
// groups of 4, such as "7k3m-q9xd-2fha-8wzn". Each zero field takes its
// default on its own. A RecoveryCodes holds no state and is safe for
// concurrent use.
//
// Invalid settings are programming errors: [RecoveryCodes.Generate]
// panics when Count is negative or Length is not 0 or between
// [MinRecoveryLength] and [MaxRecoveryLength].
type RecoveryCodes struct {
	// Count is the number of codes. Zero means [DefaultRecoveryCount].
	Count int
	// Length is the number of symbols per code, each worth 5 bits. Zero
	// means [DefaultRecoveryLength].
	Length int
	// Group is the number of symbols between hyphens in the returned
	// codes. Zero means [DefaultRecoveryGroup]; a negative value returns
	// codes without hyphens.
	Group int
}

// Generate returns Count new codes in display form, reading randomness
// from r, or from [crypto/rand.Reader] when r is nil. Pass a fixed reader
// only in tests.
//
// Show the codes to the user once and store only their digests:
// digest(NormalizeRecovery(code)), with a digest such as [RecoveryHMAC].
// Generate returns an error only when reading from r fails, and panics
// when the settings are invalid.
func (rc RecoveryCodes) Generate(r io.Reader) ([]string, error) {
	count, length, group := rc.settings()
	if r == nil {
		r = rand.Reader
	}

	raw := make([]byte, count*length)
	if _, err := io.ReadFull(r, raw); err != nil {
		return nil, fmt.Errorf("otp: read random recovery codes: %w", err)
	}

	codes := make([]string, count)

	for i := range codes {
		buf := make([]byte, 0, length+length/max(group, 1))

		for j, b := range raw[i*length : (i+1)*length] {
			if group > 0 && j > 0 && j%group == 0 {
				buf = append(buf, '-')
			}

			buf = append(buf, recoveryAlphabet[b&31])
		}

		codes[i] = string(buf)
	}

	clear(raw)

	return codes, nil
}

func (rc RecoveryCodes) settings() (count, length, group int) {
	count, length, group = rc.Count, rc.Length, rc.Group

	switch {
	case count == 0:
		count = DefaultRecoveryCount
	case count < 0:
		panic("otp: RecoveryCodes.Count must not be negative, got " + strconv.Itoa(count))
	}

	switch {
	case length == 0:
		length = DefaultRecoveryLength
	case length < MinRecoveryLength || length > MaxRecoveryLength:
		panic("otp: RecoveryCodes.Length must be 0 or 16 to 64, got " + strconv.Itoa(length))
	}

	if group == 0 {
		group = DefaultRecoveryGroup
	}

	return count, length, group
}

// NormalizeRecovery returns the canonical form of a recovery code as a
// user typed it, the form to digest both when storing and when matching.
// It drops ASCII spaces, tabs, carriage returns, line feeds and hyphens,
// lowers ASCII letters and, as Crockford's base32 does, reads the
// look-alikes "o" as "0" and "i" and "l" as "1". It does not validate: any
// other character is kept, so the result simply matches no stored digest.
func NormalizeRecovery(code string) string {
	out := make([]byte, 0, len(code))

	for i := range len(code) {
		c := code[i]
		if c >= 'A' && c <= 'Z' {
			c += 'a' - 'A'
		}

		if isRecoverySeparator(c) {
			continue
		}

		switch c {
		case 'o':
			c = '0'
		case 'i', 'l':
			c = '1'
		}

		out = append(out, c)
	}

	return string(out)
}

// isRecoverySeparator reports whether [NormalizeRecovery] drops c.
func isRecoverySeparator(c byte) bool {
	switch c {
	case ' ', '\t', '\r', '\n', '-':
		return true
	}

	return false
}

// recoveryFits reports whether code normalizes to between 1 and
// [MaxRecoveryLength] bytes. It counts the bytes [NormalizeRecovery] would
// keep without building the normal form, and stops as soon as the count
// exceeds the limit, so rejecting long input allocates nothing.
func recoveryFits(code string) bool {
	n := 0

	for i := range len(code) {
		if isRecoverySeparator(code[i]) {
			continue
		}

		n++
		if n > MaxRecoveryLength {
			return false
		}
	}

	return n > 0
}

// RecoveryHMAC returns a digest function for [MatchRecovery] and for
// storing codes: HMAC-SHA-256 under key of the user ID and the normalized
// code, so a digest leaked from one account cannot be matched against
// another and an attacker without the key cannot test guesses offline.
//
// The message is the 8-byte big-endian length of userID, userID, then the
// normalized code. Keep key outside the database, at least 32 random bytes,
// and keep it stable: changing it invalidates every stored digest.
// RecoveryHMAC panics when key is shorter than 16 bytes.
func RecoveryHMAC(key []byte, userID string) func(norm string) []byte {
	if len(key) < 16 {
		panic("otp: RecoveryHMAC key must be at least 16 bytes")
	}

	key = append([]byte(nil), key...)

	return func(norm string) []byte {
		var n [8]byte
		binary.BigEndian.PutUint64(n[:], uint64(len(userID)))

		mac := hmac.New(sha256.New, key)
		mac.Write(n[:])
		mac.Write([]byte(userID))
		mac.Write([]byte(norm))

		return mac.Sum(nil)
	}
}

// MatchRecovery normalizes code with [NormalizeRecovery], digests it once
// with digest and compares the result with every entry of stored, the
// digests of the user's unused codes. It returns the index of the matching
// entry and true, or -1 and false.
//
// Every entry is compared in constant time and the scan never stops early,
// so timing reveals neither whether nor where a code matched. Entries that
// are nil or empty never match, so a used code can be blanked in place.
// Input that normalizes to nothing or to more than [MaxRecoveryLength]
// bytes is rejected without calling digest.
//
// On a match, remove or mark the code used atomically, only if it is still
// unused, so the same code cannot be redeemed twice by concurrent requests.
func MatchRecovery(digest func(norm string) []byte, code string, stored [][]byte) (index int, ok bool) {
	if !recoveryFits(code) {
		return -1, false
	}

	got := digest(NormalizeRecovery(code))
	if len(got) == 0 {
		return -1, false
	}

	idx, found := -1, 0

	for i, s := range stored {
		eq := subtle.ConstantTimeCompare(s, got)
		idx = subtle.ConstantTimeSelect(eq&^found, i, idx)
		found |= eq
	}

	return idx, found == 1
}

// MatchRecoveryAny is [MatchRecovery] for codes stored under several
// digest functions, such as [RecoveryHMAC] under the current key and under
// rotated-out keys. digests lists them in order of preference, the current
// one first. It normalizes code once, digests it with every function and
// compares each result with every entry of stored. It returns the index of
// the matching entry, the index in digests of the function that produced
// the match, and true; or -1, -1 and false.
//
// When several pairs match, the lowest key index wins, then the lowest
// entry index. A caller whose key is greater than 0 matched a code stored
// under an older key and should store the code again under digests[0]
// (digest it with digests[0] of [NormalizeRecovery] of the typed code) while
// it marks the old entry used.
//
// Every pair is compared in constant time and the scan never stops early,
// so timing reveals neither whether, where nor under which key a code
// matched. Entries that are nil or empty never match, and nil functions in
// digests or functions that return an empty digest are skipped. Input that
// normalizes to nothing or to more than [MaxRecoveryLength] bytes is
// rejected without calling any digest function. The same single-use rules
// as for [MatchRecovery] apply to the matched entry.
func MatchRecoveryAny(digests []func(norm string) []byte, code string, stored [][]byte) (index, key int, ok bool) {
	if !recoveryFits(code) {
		return -1, -1, false
	}

	norm := NormalizeRecovery(code)
	idx, keyIdx, found := -1, -1, 0

	for k, digest := range digests {
		if digest == nil {
			continue
		}

		got := digest(norm)
		if len(got) == 0 {
			continue
		}

		for i, s := range stored {
			eq := subtle.ConstantTimeCompare(s, got)
			take := eq &^ found
			idx = subtle.ConstantTimeSelect(take, i, idx)
			keyIdx = subtle.ConstantTimeSelect(take, k, keyIdx)
			found |= eq
		}
	}

	return idx, keyIdx, found == 1
}
