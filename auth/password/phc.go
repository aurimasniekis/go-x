package password

import (
	"encoding/base64"
	"fmt"
	"strconv"
	"strings"
)

// The PHC string format for Argon2id, as written by the reference
// implementation:
//
//	$argon2id$v=19$m=<memory>,t=<time>,p=<threads>$<salt>$<key>
//
// with the salt and key in standard base64 without padding. decode accepts
// only the canonical form that encode writes, so a successfully decoded
// string re-encodes to itself.
const (
	phcAlgorithm = "argon2id"
	phcVersion   = 19
	// maxPHCLen bounds the stored string before any parsing. The longest
	// canonical string within the parameter bounds is under 220 bytes.
	maxPHCLen = 256
)

// encode formats a PHC string.
func encode(p Params, salt, key []byte) string {
	enc := base64.RawStdEncoding
	var b strings.Builder
	b.Grow(64 + enc.EncodedLen(len(salt)) + enc.EncodedLen(len(key)))
	b.WriteString("$" + phcAlgorithm + "$v=")
	b.WriteString(strconv.Itoa(phcVersion))
	b.WriteString("$m=")
	b.WriteString(strconv.FormatUint(uint64(p.Memory), 10))
	b.WriteString(",t=")
	b.WriteString(strconv.FormatUint(uint64(p.Time), 10))
	b.WriteString(",p=")
	b.WriteString(strconv.FormatUint(uint64(p.Threads), 10))
	b.WriteByte('$')
	b.WriteString(enc.EncodeToString(salt))
	b.WriteByte('$')
	b.WriteString(enc.EncodeToString(key))
	return b.String()
}

// decode parses a PHC string written by encode. It returns an error
// wrapping [ErrMalformedHash] or [ErrUnsupportedHash]; the error never
// quotes the input.
func decode(s string) (Params, []byte, []byte, error) {
	var p Params
	if len(s) > maxPHCLen {
		return p, nil, nil, fmt.Errorf("%w: longer than %d bytes", ErrMalformedHash, maxPHCLen)
	}
	parts := strings.Split(s, "$")
	if len(parts) != 6 || parts[0] != "" {
		return p, nil, nil, fmt.Errorf("%w: not a PHC string with five fields", ErrMalformedHash)
	}
	if parts[1] != phcAlgorithm {
		return p, nil, nil, fmt.Errorf("%w: algorithm is not %s", ErrUnsupportedHash, phcAlgorithm)
	}
	v, ok := strings.CutPrefix(parts[2], "v=")
	if !ok {
		return p, nil, nil, fmt.Errorf("%w: missing version", ErrMalformedHash)
	}
	version, ok := parseDecimal(v, 32)
	if !ok {
		return p, nil, nil, fmt.Errorf("%w: bad version", ErrMalformedHash)
	}
	if version != phcVersion {
		return p, nil, nil, fmt.Errorf("%w: version %d, want %d", ErrUnsupportedHash, version, phcVersion)
	}
	fields := strings.Split(parts[3], ",")
	if len(fields) != 3 {
		return p, nil, nil, fmt.Errorf("%w: want parameters m, t and p", ErrMalformedHash)
	}
	m, okM := parseParam(fields[0], "m=", 32)
	t, okT := parseParam(fields[1], "t=", 32)
	threads, okP := parseParam(fields[2], "p=", 8)
	if !okM || !okT || !okP {
		return p, nil, nil, fmt.Errorf("%w: bad parameters", ErrMalformedHash)
	}
	salt, ok := decodeB64(parts[4])
	if !ok {
		return p, nil, nil, fmt.Errorf("%w: bad salt encoding", ErrMalformedHash)
	}
	key, ok := decodeB64(parts[5])
	if !ok {
		return p, nil, nil, fmt.Errorf("%w: bad key encoding", ErrMalformedHash)
	}
	p = Params{
		Memory:  uint32(m),
		Time:    uint32(t),
		Threads: uint8(threads),
		KeyLen:  uint32(len(key)),
		SaltLen: uint32(len(salt)),
	}
	if reason := p.check(); reason != "" {
		return Params{}, nil, nil, fmt.Errorf("%w: %s", ErrUnsupportedHash, reason)
	}
	return p, salt, key, nil
}

// parseParam parses "<name><decimal>".
func parseParam(s, name string, bits int) (uint64, bool) {
	v, ok := strings.CutPrefix(s, name)
	if !ok {
		return 0, false
	}
	return parseDecimal(v, bits)
}

// parseDecimal parses a canonical unsigned decimal: digits only, no sign
// and no leading zero, fitting in bits.
func parseDecimal(s string, bits int) (uint64, bool) {
	if s == "" || len(s) > 10 || (len(s) > 1 && s[0] == '0') {
		return 0, false
	}
	for i := range len(s) {
		if s[i] < '0' || s[i] > '9' {
			return 0, false
		}
	}
	v, err := strconv.ParseUint(s, 10, bits)
	if err != nil {
		return 0, false
	}
	return v, true
}

// decodeB64 decodes canonical unpadded standard base64. The decoder would
// skip line breaks and the strict mode alone would not reject them, so
// the alphabet is checked first.
func decodeB64(s string) ([]byte, bool) {
	if s == "" {
		return nil, false
	}
	for i := range len(s) {
		c := s[i]
		if (c < 'A' || c > 'Z') && (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '+' && c != '/' {
			return nil, false
		}
	}
	b, err := base64.RawStdEncoding.Strict().DecodeString(s)
	if err != nil {
		return nil, false
	}
	return b, true
}
