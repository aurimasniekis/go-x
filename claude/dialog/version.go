package dialog

import (
	"cmp"
	"strconv"
	"strings"
)

// version is a Claude Code version, MAJOR.MINOR.PATCH.
type version [3]int

// parseVersion parses the first "MAJOR.MINOR.PATCH" in s, so it accepts
// "2.1.336", "v2.1.336" and "2.1.336 (Claude Code)", the output of
// "claude --version".
func parseVersion(s string) (version, bool) {
	for i := range len(s) {
		if !isDigit(s[i]) || (i > 0 && isDigit(s[i-1])) {
			continue
		}
		if v, ok := parseTriple(s[i:]); ok {
			return v, true
		}
	}
	return version{}, false
}

// parseTriple parses "N.N.N" at the start of s.
func parseTriple(s string) (version, bool) {
	var v version
	for i := range v {
		end := 0
		for end < len(s) && isDigit(s[end]) {
			end++
		}
		if end == 0 || end > 9 {
			return version{}, false
		}
		n, err := strconv.Atoi(s[:end])
		if err != nil {
			return version{}, false
		}
		v[i] = n
		s = s[end:]
		if i < 2 {
			rest, ok := strings.CutPrefix(s, ".")
			if !ok {
				return version{}, false
			}
			s = rest
		}
	}
	return v, true
}

func isDigit(b byte) bool { return '0' <= b && b <= '9' }

// compare returns -1, 0 or +1 when v is older than, the same as or newer
// than w.
func (v version) compare(w version) int {
	for i := range v {
		if c := cmp.Compare(v[i], w[i]); c != 0 {
			return c
		}
	}
	return 0
}
