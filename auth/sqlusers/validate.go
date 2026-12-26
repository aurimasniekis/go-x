package sqlusers

import (
	"context"
	"fmt"
	"net/mail"
	"regexp"
	"strconv"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/apperr"
)

const (
	maxUsername    = 64
	maxDisplayName = 200
	maxGroupName   = 64
	maxDescription = 1000
	maxEmail       = 254
	maxLocalPart   = 64
)

// The pattern is matched before lower-casing, so that no non-ASCII character
// that lower-cases into the ASCII range gets through.
var usernameRE = regexp.MustCompile(`^[A-Za-z0-9._-]{2,64}$`)

func normalizeUsername(s string) (string, error) {
	s = strings.TrimSpace(s)
	if !usernameRE.MatchString(s) {
		return "", fail(apperr.CodeInvalid, ErrInvalidUsername,
			"a username is 2 to 64 characters: a-z, 0-9, dot, dash and underscore")
	}
	return strings.ToLower(s), nil
}

// usernameBase cleans the name an SSO provider suggests.
func usernameBase(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "@")
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'A' && r <= 'Z':
			b.WriteRune(r + 'a' - 'A')
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '.', r == '-', r == '_':
			b.WriteRune(r)
		case r == ' ':
			b.WriteByte('-')
		}
	}
	out := strings.Trim(b.String(), ".-_")
	if len(out) < 2 {
		return "user"
	}
	return out[:min(len(out), maxUsername)]
}

// maxSuffix is the last numeric suffix tried before a random one.
const maxSuffix = 100

// freeUsername returns a username made from name that no account has.
func freeUsername(ctx context.Context, q renamed, name string) (string, error) {
	base := usernameBase(name)
	candidate := base
	for n := 2; ; n++ {
		taken, err := q.has(ctx, "SELECT 1 FROM auth_users WHERE username = ?", candidate)
		if err != nil || !taken {
			return candidate, err
		}
		suffix := "-" + strconv.Itoa(n)
		if n > maxSuffix {
			id, err := newID("x")
			if err != nil {
				return "", fmt.Errorf("username: %w", err)
			}
			suffix = "-" + id[len("x_"):]
		}
		candidate = base[:min(len(base), maxUsername-len(suffix))] + suffix
	}
}

// normalizeEmail trims s and lower-cases its domain; empty means none. The
// error never contains the address.
func normalizeEmail(s string) (string, error) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", nil
	}
	invalid := fail(apperr.CodeInvalid, ErrInvalidEmail, "not a valid e-mail address")
	if len(s) > maxEmail || !utf8.ValidString(s) {
		return "", invalid
	}
	// Only a bare address parses back to the input: no display name, comment,
	// quoted local part, list or line break.
	a, err := mail.ParseAddress(s)
	if err != nil || a.Name != "" || a.Address != s {
		return "", invalid
	}
	at := strings.LastIndexByte(s, '@')
	local, domain := s[:at], s[at+1:]
	if len(local) > maxLocalPart || strings.HasPrefix(domain, "[") {
		return "", invalid
	}
	return local + "@" + strings.ToLower(domain), nil
}

func normalizeGroupName(s string) (string, error) {
	s = strings.TrimSpace(s)
	if n := utf8.RuneCountInString(s); n < 1 || n > maxGroupName || !utf8.ValidString(s) ||
		strings.ContainsFunc(s, invisible) {
		return "", fail(apperr.CodeInvalid, ErrInvalidGroupName,
			"a group name is 1 to 64 characters without control or format characters")
	}
	return s, nil
}

// invisible reports control, format (zero-width, direction overrides) and line
// separator characters, with which two names could look the same.
func invisible(r rune) bool {
	return unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp)
}

func normalizeDisplayName(s string) (string, error) {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > maxDisplayName {
		return "", fail(apperr.CodeInvalid, ErrInvalidDisplayName, "a display name is at most 200 characters")
	}
	return s, nil
}

// cutDisplayName cuts a name that comes from an SSO provider to the limit.
func cutDisplayName(s string) string {
	s = strings.TrimSpace(s)
	if r := []rune(s); len(r) > maxDisplayName {
		s = strings.TrimSpace(string(r[:maxDisplayName]))
	}
	return s
}

func normalizeDescription(s string) (string, error) {
	s = strings.TrimSpace(s)
	if utf8.RuneCountInString(s) > maxDescription {
		return "", fail(apperr.CodeInvalid, ErrInvalidDescription, "a description is at most 1000 characters")
	}
	return s, nil
}
