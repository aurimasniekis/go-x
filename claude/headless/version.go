package headless

import (
	"cmp"
	"fmt"
	"strconv"
	"strings"
)

// MinimumVersion is the oldest Claude Code CLI version this package
// supports, the first with --permission-prompts. [WithMinVersion] checks
// a floor of the caller's choice; nothing checks this one automatically.
const MinimumVersion = "2.1.259"

// TestedVersion is the Claude Code CLI version this package was last
// checked against.
const TestedVersion = "2.1.346"

// Version is a Claude Code CLI version, such as 2.1.346. The zero Version
// is unknown and sorts before every real one.
type Version struct {
	Major, Minor, Patch int
}

// ParseVersion parses the first "MAJOR.MINOR.PATCH" in s, so it accepts
// the output of "claude --version" ("2.1.346 (Claude Code)"), a leading
// "v" and pre-release or build suffixes, which it ignores. It returns an
// error wrapping [ErrInvalidVersion] when s holds no such version.
func ParseVersion(s string) (Version, error) {
	for i := range len(s) {
		if !isDigit(s[i]) || (i > 0 && isDigit(s[i-1])) {
			continue
		}
		if v, ok := parseTriple(s[i:]); ok {
			return v, nil
		}
	}
	return Version{}, fmt.Errorf("%w: %q", ErrInvalidVersion, s)
}

// parseTriple parses "N.N.N" at the start of s.
func parseTriple(s string) (Version, bool) {
	var parts [3]int
	for i := range parts {
		end := 0
		for end < len(s) && isDigit(s[end]) {
			end++
		}
		if end == 0 || end > 9 {
			return Version{}, false
		}
		n, err := strconv.Atoi(s[:end])
		if err != nil {
			return Version{}, false
		}
		parts[i] = n
		s = s[end:]
		if i < 2 {
			if !strings.HasPrefix(s, ".") {
				return Version{}, false
			}
			s = s[1:]
		}
	}
	return Version{Major: parts[0], Minor: parts[1], Patch: parts[2]}, true
}

func isDigit(b byte) bool { return '0' <= b && b <= '9' }

// Compare returns -1, 0 or +1 when v is older than, the same as or newer
// than w.
func (v Version) Compare(w Version) int {
	if c := cmp.Compare(v.Major, w.Major); c != 0 {
		return c
	}
	if c := cmp.Compare(v.Minor, w.Minor); c != 0 {
		return c
	}
	return cmp.Compare(v.Patch, w.Patch)
}

// String returns "MAJOR.MINOR.PATCH".
func (v Version) String() string {
	return strconv.Itoa(v.Major) + "." + strconv.Itoa(v.Minor) + "." + strconv.Itoa(v.Patch)
}
