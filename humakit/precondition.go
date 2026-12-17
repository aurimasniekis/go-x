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
//
// The format is stable API: the tag is a double quote, the lowercase hex of the
// first 16 bytes of the SHA-256 of json.Marshal(v), and a double quote (34
// characters). For example ETag(int64(3)) is "4e07408562bedb8b60ce05c1decfe3ad"
// (with the quotes). Clients may rely on it, but should normally just echo the
// tag the server sent (see [ETagField]) instead of computing it.
func ETag(v any) string {
	b, err := json.Marshal(v)
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return `"` + hex.EncodeToString(sum[:16]) + `"`
}

// ETagField is an embeddable "etag" field for list items, so a client that
// lists resources gets the tag it must send as If-Match without computing it:
// embed it in the item type and fill it with [TagItems].
type ETagField struct {
	ETag string `json:"etag,omitempty" doc:"Entity tag of this version: send it as If-Match when updating"`
}

// SetETag sets the tag; it makes *ETagField (and any type embedding it) usable
// with [TagItems].
func (f *ETagField) SetETag(tag string) { f.ETag = tag }

// TagItems sets the ETag of every item to [ETag] of version(item), typically
// the item's version or updated-at value, and returns items. T must embed
// [ETagField] (or have a SetETag method on its pointer). It changes the items
// in place; the tag matches what a read of the single item would send when
// both use the same version value.
func TagItems[T any, P interface {
	*T
	SetETag(string)
}](items []T, version func(T) any) []T {
	for i := range items {
		P(&items[i]).SetETag(ETag(version(items[i])))
	}
	return items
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
