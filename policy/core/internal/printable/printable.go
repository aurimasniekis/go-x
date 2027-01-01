// Package printable makes text from policy files and inputs safe to show to a
// person: nothing in it can move the cursor, erase or hide other text, start a
// line or change the direction of reading.
package printable

import (
	"bytes"
	"fmt"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf16"
	"unicode/utf8"
)

// visible reports whether r shows as itself. Controls, line breaks, format
// characters such as bidi and zero width ones, other spaces than the ASCII one
// and characters that render as nothing do not.
func visible(r rune) bool {
	const brailleBlank = 0x2800
	return unicode.IsPrint(r) && r != brailleBlank &&
		!unicode.In(r, unicode.Other_Default_Ignorable_Code_Point, unicode.Variation_Selector)
}

// Text returns s on one line, with every character that is not visible, and
// every byte that is not UTF-8, written as a Go escape such as \n or \u202e.
// Backslashes stay as they are.
func Text(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		switch {
		case r == utf8.RuneError && n == 1:
			fmt.Fprintf(&b, `\x%02x`, s[i])
		case visible(r):
			b.WriteRune(r)
		default:
			quoted := strconv.QuoteRuneToASCII(r)
			b.WriteString(quoted[1 : len(quoted)-1])
		}
		i += n
	}
	return b.String()
}

// JSON is Text for encoded JSON: it writes what is not visible as JSON unicode
// escapes, so the values stay the same. Line breaks are kept: an encoder writes
// those of a string as escapes, so the others are indentation.
func JSON(data []byte) []byte {
	var b bytes.Buffer
	for _, r := range string(data) {
		switch {
		case r == '\n' || visible(r):
			b.WriteRune(r)
		case r > 0xffff:
			high, low := utf16.EncodeRune(r)
			fmt.Fprintf(&b, `\u%04x\u%04x`, high, low)
		default:
			fmt.Fprintf(&b, `\u%04x`, r)
		}
	}
	return b.Bytes()
}
