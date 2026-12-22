package natsoutbox

import (
	"fmt"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/outbox"
)

// MaxSubjectLength is the longest subject, in bytes, [ValidateSubject]
// accepts. It leaves room in the server's default 4096-byte protocol line,
// above which the server drops the connection.
const MaxSubjectLength = 2048

// SubjectFunc maps an outbox message to the subject it is published to. It
// must return the same subject every time for the same message. An error that
// wraps [ErrInvalidSubject] is permanent; any other error is temporary.
type SubjectFunc func(outbox.Message) (string, error)

// ValidateSubject checks that s can be published to: not empty, at most
// [MaxSubjectLength] bytes of valid UTF-8, no empty token between dots, no
// whitespace or control characters, and no token that is a wildcard (* or >).
// It returns nil or an error wrapping [ErrInvalidSubject].
func ValidateSubject(s string) error {
	switch {
	case s == "":
		return fmt.Errorf("%w: empty", ErrInvalidSubject)
	case len(s) > MaxSubjectLength:
		return fmt.Errorf("%w: %d bytes, the limit is %d", ErrInvalidSubject, len(s), MaxSubjectLength)
	case !utf8.ValidString(s):
		return fmt.Errorf("%w: %q is not valid UTF-8", ErrInvalidSubject, s)
	case strings.ContainsFunc(s, blank):
		return fmt.Errorf("%w: %q has whitespace or control characters", ErrInvalidSubject, s)
	}
	for token := range strings.SplitSeq(s, ".") {
		switch token {
		case "":
			return fmt.Errorf("%w: %q has an empty token", ErrInvalidSubject, s)
		case "*", ">":
			return fmt.Errorf("%w: %q has a wildcard token", ErrInvalidSubject, s)
		}
	}
	return nil
}

// SanitizeToken turns s into one subject token: dots, wildcard characters,
// whitespace, control characters and invalid UTF-8 become "_", and an empty s
// becomes "_". Different inputs can give the same token. It does not limit
// the length.
func SanitizeToken(s string) string {
	if s == "" {
		return "_"
	}
	return strings.Map(func(r rune) rune {
		if r == '.' || r == '*' || r == '>' || r == utf8.RuneError || blank(r) {
			return '_'
		}
		return r
	}, s)
}

func blank(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }

// EventSubject returns a [SubjectFunc] for subjects of the form
//
//	evt.<app>.<type>.<subject tokens>
//
// The type tokens are Message.Type split on dots, without a leading "<app>."
// and without a trailing version token such as ".v1" (versions belong in the
// message, not the subject). The subject tokens are Message.Subject split on
// dots. Every token goes through [SanitizeToken]; case is kept. For example,
// with app "shop", type "shop.order.created.v1" and subject "eu.42" give
// "evt.shop.order.created.eu.42".
//
// app must be a single token that SanitizeToken leaves unchanged, otherwise
// EventSubject returns an error wrapping [ErrInvalidOption]. The returned
// function returns an error wrapping [ErrInvalidSubject] when the type or the
// subject is empty or has an empty token.
func EventSubject(app string) (SubjectFunc, error) {
	if app == "" || SanitizeToken(app) != app {
		return nil, fmt.Errorf("%w: app %q is not a subject token", ErrInvalidOption, app)
	}
	return func(m outbox.Message) (string, error) {
		typ := trimVersion(strings.TrimPrefix(m.Type, app+"."))
		b := []string{"evt", app}
		for _, part := range []struct{ name, value string }{{"type", typ}, {"subject", m.Subject}} {
			for token := range strings.SplitSeq(part.value, ".") {
				if token == "" {
					return "", fmt.Errorf("%w: message %s %q is empty or has an empty token", ErrInvalidSubject, part.name, part.value)
				}
				b = append(b, SanitizeToken(token))
			}
		}
		return strings.Join(b, "."), nil
	}, nil
}

// trimVersion removes a last token "v<digits>" from typ.
func trimVersion(typ string) string {
	rest, last, found := strings.CutLast(typ, ".")
	digits, ok := strings.CutPrefix(last, "v")
	if !found || !ok || digits == "" || strings.Trim(digits, "0123456789") != "" {
		return typ
	}
	return rest
}
