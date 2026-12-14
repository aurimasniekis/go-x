package memory

import (
	"fmt"
	"strings"
)

// MaxScopeSegments is the largest number of segments in a [Scope].
const MaxScopeSegments = 8

// MaxScopeBytes is the longest scope string a backend is given: the longest
// valid [Scope] (8 segments of 64 bytes and their separators) plus the
// store's ".gc" bookkeeping segment.
const MaxScopeBytes = MaxScopeSegments*64 + MaxScopeSegments - 1 + len("/.gc")

// Scope addresses one collection: an ordered list of segments chosen by the
// caller, such as {"project", "demo", "role", "planner"}. Each segment is 1 to
// 64 bytes of lower-case ASCII letters, digits, '.', '_' and '-', starting
// with a letter or digit; a scope has 1 to [MaxScopeSegments] segments. The
// library gives the segments no meaning: "project/demo" and
// "project/demo/role/planner" are unrelated collections.
type Scope []string

// ParseScope parses a slash-separated scope such as "project/demo". It returns
// an error wrapping [ErrInvalidScope] when the result is not valid.
func ParseScope(s string) (Scope, error) {
	sc := Scope(strings.Split(s, "/"))
	if err := sc.Validate(); err != nil {
		return nil, err
	}
	return sc, nil
}

// MustParseScope is like [ParseScope] but panics on an invalid scope. Use it
// for constants.
func MustParseScope(s string) Scope {
	sc, err := ParseScope(s)
	if err != nil {
		panic(err)
	}
	return sc
}

// String returns the segments joined by "/".
func (s Scope) String() string { return strings.Join(s, "/") }

// Validate returns an error wrapping [ErrInvalidScope] when s is not a valid
// scope.
func (s Scope) Validate() error {
	if len(s) == 0 || len(s) > MaxScopeSegments {
		return fmt.Errorf("%w: %d segments, want 1 to %d", ErrInvalidScope, len(s), MaxScopeSegments)
	}
	for _, seg := range s {
		if !validSegment(seg) {
			return fmt.Errorf("%w: segment %q", ErrInvalidScope, seg)
		}
	}
	return nil
}

func validSegment(seg string) bool {
	if seg == "" || len(seg) > 64 {
		return false
	}
	for i := range len(seg) {
		c := seg[i]
		switch {
		case c >= 'a' && c <= 'z', c >= '0' && c <= '9':
		case (c == '.' || c == '_' || c == '-') && i > 0:
		default:
			return false
		}
	}
	return true
}

// gcScope is the key under which the store keeps a collection's maintenance
// state in [Heads]: the scope plus a ".gc" segment, which no valid scope has.
func gcScope(s Scope) Scope {
	out := make(Scope, len(s), len(s)+1)
	copy(out, s)
	return append(out, ".gc")
}
