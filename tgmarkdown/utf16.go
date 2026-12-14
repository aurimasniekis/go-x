package tgmarkdown

import "unicode/utf16"

// UTF16Len returns the length of s in UTF-16 code units, which is how
// Telegram counts message length and entity offsets. A rune outside the Basic
// Multilingual Plane (most emoji) counts as two units; each byte of invalid
// UTF-8 counts as one unit, as the replacement character it becomes when
// sent. UTF16Len is safe for concurrent use.
func UTF16Len(s string) int {
	n := 0
	for _, r := range s {
		if r >= 0x10000 {
			n += 2
		} else {
			n++
		}
	}
	return n
}

func utf16Decode(u []uint16) string { return string(utf16.Decode(u)) }
