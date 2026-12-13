package config

import (
	"math/big"
	"strconv"
	"strings"
)

// ByteSize is a number of bytes that reads and writes sizes like "512",
// "64KB", "1.5MiB" or "10 GB". It implements [encoding.TextMarshaler] and
// [encoding.TextUnmarshaler]. In a YAML file a plain integer is a number of
// bytes.
type ByteSize int64

// Byte sizes. The decimal units (KB, MB, ...) are powers of 1000, the binary
// units (KiB, MiB, ...) powers of 1024.
const (
	Byte ByteSize = 1
	KB            = 1000 * Byte
	MB            = 1000 * KB
	GB            = 1000 * MB
	TB            = 1000 * GB
	PB            = 1000 * TB
	EB            = 1000 * PB
	KiB           = 1024 * Byte
	MiB           = 1024 * KiB
	GiB           = 1024 * MiB
	TiB           = 1024 * GiB
	PiB           = 1024 * TiB
	EiB           = 1024 * PiB
)

// maxSizeDigits bounds the digits of a size's number, which keeps the exact
// arithmetic cheap on hostile input.
const maxSizeDigits = 40

// ParseByteSize parses a size: a decimal number (base 10 only, with an
// optional leading "-" so that [ByteSize.String] output reads back), optional
// spaces, and an optional unit. Units are B, KB, MB, GB, TB, PB, EB (powers
// of 1000) and KiB, MiB, GiB, TiB, PiB, EiB (powers of 1024), in any letter
// case; no unit means bytes. A fraction is allowed when the result is a whole
// number of bytes ("1.5KiB" is 1536). It returns an error wrapping
// [ErrInvalidValue] for anything else, including a result above the int64
// range.
func ParseByteSize(s string) (ByteSize, error) {
	t := strings.TrimSpace(s)
	neg := strings.HasPrefix(t, "-")
	t = strings.TrimPrefix(t, "-")
	i := 0
	for i < len(t) && (t[i] >= '0' && t[i] <= '9' || t[i] == '.') {
		i++
	}
	num, unit := t[:i], strings.TrimSpace(t[i:])
	if len(num) > maxSizeDigits {
		return 0, invalidf("byte size %s out of range", quote(trunc(s)))
	}
	whole, frac, hasDot := strings.Cut(num, ".")
	if !allDigits(whole) || hasDot && !allDigits(frac) {
		return 0, invalidf("invalid byte size %s: use a number with an optional unit, like 512, 64KB or 1.5MiB", quote(s))
	}
	mult, ok := byteUnit(unit)
	if !ok {
		return 0, invalidf("invalid byte size %s: unknown unit %s (use B, KB, MB, GB, TB, PB, EB, KiB, MiB, GiB, TiB, PiB or EiB)",
			quote(s), quote(unit))
	}
	r, ok := new(big.Rat).SetString(num)
	if !ok {
		return 0, invalidf("invalid byte size %s", quote(s))
	}
	r.Mul(r, new(big.Rat).SetInt64(int64(mult)))
	if neg {
		r.Neg(r)
	}
	if !r.IsInt() {
		return 0, invalidf("invalid byte size %s: not a whole number of bytes", quote(s))
	}
	if !r.Num().IsInt64() {
		return 0, invalidf("byte size %s out of range", quote(s))
	}
	return ByteSize(r.Num().Int64()), nil
}

// trunc shortens s for an error message.
func trunc(s string) string {
	if len(s) > 40 {
		return s[:40] + "..."
	}
	return s
}

func byteUnit(unit string) (ByteSize, bool) {
	switch strings.ToLower(unit) {
	case "", "b":
		return Byte, true
	case "kb":
		return KB, true
	case "mb":
		return MB, true
	case "gb":
		return GB, true
	case "tb":
		return TB, true
	case "pb":
		return PB, true
	case "eb":
		return EB, true
	case "kib":
		return KiB, true
	case "mib":
		return MiB, true
	case "gib":
		return GiB, true
	case "tib":
		return TiB, true
	case "pib":
		return PiB, true
	case "eib":
		return EiB, true
	default:
		return 0, false
	}
}

// String returns the size with the smallest number in a unit that divides
// it exactly, binary units winning ties: 2048 is "2KiB", 3000 is "3KB",
// 10^10 is "10GB", 1500 is "1500B" and 0 is "0B". [ParseByteSize] reads the
// result back.
func (b ByteSize) String() string {
	if b == 0 {
		return "0B"
	}
	sign, u := "", uint64(b)
	if b < 0 {
		sign, u = "-", uint64(-(b+1))+1
	}
	type unit struct {
		size uint64
		name string
	}
	units := [...]unit{
		{uint64(EiB), "EiB"},
		{uint64(PiB), "PiB"},
		{uint64(TiB), "TiB"},
		{uint64(GiB), "GiB"},
		{uint64(MiB), "MiB"},
		{uint64(KiB), "KiB"},
		{uint64(EB), "EB"},
		{uint64(PB), "PB"},
		{uint64(TB), "TB"},
		{uint64(GB), "GB"},
		{uint64(MB), "MB"},
		{uint64(KB), "KB"},
	}
	q, name := u, "B"
	for _, x := range units {
		if u%x.size == 0 && u/x.size < q {
			q, name = u/x.size, x.name
		}
	}
	return sign + strconv.FormatUint(q, 10) + name
}

// MarshalText returns b.String().
func (b ByteSize) MarshalText() ([]byte, error) { return []byte(b.String()), nil }

// UnmarshalText parses text with [ParseByteSize].
func (b *ByteSize) UnmarshalText(text []byte) error {
	v, err := ParseByteSize(string(text))
	if err != nil {
		return err
	}
	*b = v
	return nil
}
