package settings

import (
	"strconv"

	"github.com/aurimasniekis/go-x/apperr"
)

// Version counts the writes of a section: 0 while nothing is stored, then one
// more with every [Section.Put]. It is a plain value, safe to copy.
type Version int64

// ETag returns v as a strong HTTP entity tag, the number in double quotes:
// Version(3).ETag() is "\"3\"".
func (v Version) ETag() string { return `"` + strconv.FormatInt(int64(v), 10) + `"` }

// ParseETag parses a tag made by [Version.ETag], for example the value of an
// If-Match header. Every failure wraps [ErrVersion]: an empty s has the code
// precondition_required (428), anything else that is not such a tag (a weak
// tag, "*", a list, a negative or zero-padded number) precondition_failed
// (412), because it cannot match any version.
func ParseETag(s string) (Version, error) {
	if s == "" {
		return 0, apperr.Wrap(apperr.CodePreconditionRequired, ErrVersion, "the current version is required")
	}
	if len(s) >= 3 && s[0] == '"' && s[len(s)-1] == '"' {
		digits := s[1 : len(s)-1]
		n, err := strconv.ParseUint(digits, 10, 63)
		if err == nil && strconv.FormatUint(n, 10) == digits {
			return Version(n), nil
		}
	}
	return 0, apperr.Wrap(apperr.CodePrecondition, ErrVersion, "not a version tag")
}
