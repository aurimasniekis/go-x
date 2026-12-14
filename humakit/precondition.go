package humakit

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strings"

	"github.com/aurimasniekis/go-x/apperr"
)

// IfMatchInput is the If-Match request header as a huma input: embed it in an
// operation's input struct and pass IfMatch to [IfMatch].
type IfMatchInput struct {
	IfMatch string `header:"If-Match" doc:"Entity tag of the resource version this update is based on"`
}

// ETag returns a strong entity tag, quoted, for the JSON encoding of v: the
// same value always gives the same tag, so it can be sent as the ETag header
// and compared by [IfMatch]. It returns "" when v cannot be encoded as JSON.
func ETag(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

// IfMatch checks the value of an If-Match request header against the
// current entity tag of the resource (see [ETag]).
//
// It returns an error matching [apperr.ErrPreconditionRequired] (428) when the
// header is empty, and one matching [apperr.ErrPrecondition] (412) when no
// listed tag equals current. The header is a comma-separated list of tags, or
// "*", which matches any existing resource, that is when current is not
// empty. Comparison is strong, as RFC 9110 requires for If-Match: a weak
// tag (W/"...") never matches.
func IfMatch(header, current string) error {
	header = strings.TrimSpace(header)
	if header == "" {
		return apperr.New(apperr.CodePreconditionRequired, "If-Match with the current ETag is required")
	}
	if current != "" {
		for tag := range strings.SplitSeq(header, ",") {
			tag = strings.TrimSpace(tag)
			if tag == "*" || tag == current && !strings.HasPrefix(tag, "W/") {
				return nil
			}
		}
	}
	return apperr.New(apperr.CodePrecondition, "the resource changed: its ETag no longer matches If-Match")
}
