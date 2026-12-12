package otp

import (
	"errors"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// ErrInvalidLabel is returned by [TOTP.URI] when the account is empty or
// the issuer or account contains a colon, which the otpauth label format
// reserves as their separator.
var ErrInvalidLabel = errors.New("otp: invalid issuer or account")

// URI returns the otpauth:// provisioning URI for secret, the text to put
// in the QR code that authenticator apps scan:
//
//	otpauth://totp/Example:alice@example.com?secret=...&issuer=Example&algorithm=SHA1&digits=6&period=30
//
// issuer names the service and is optional but recommended; it appears in
// the label and as the issuer parameter. account identifies the user, for
// example an email address. Both are percent-encoded, spaces as %20.
// digits and period are always included, so apps that ignore defaults
// still compute the right codes.
//
// URI returns an error wrapping [ErrInvalidLabel] when account is empty or
// either value contains a colon. The URI contains the secret: treat it
// like the secret itself, never log or store it. URI panics when Digits or
// Period is invalid.
func (t TOTP) URI(secret []byte, issuer, account string) (string, error) {
	if account == "" {
		return "", fmt.Errorf("%w: empty account", ErrInvalidLabel)
	}

	if strings.Contains(issuer, ":") || strings.Contains(account, ":") {
		return "", fmt.Errorf("%w: colon in issuer or account", ErrInvalidLabel)
	}

	label := url.PathEscape(account)
	if issuer != "" {
		label = url.PathEscape(issuer) + ":" + label
	}

	var b strings.Builder

	b.WriteString("otpauth://totp/")
	b.WriteString(label)
	b.WriteString("?secret=")
	b.WriteString(EncodeSecret(secret))

	if issuer != "" {
		b.WriteString("&issuer=")
		b.WriteString(queryEscape(issuer))
	}

	b.WriteString("&algorithm=SHA1&digits=")
	b.WriteString(strconv.Itoa(t.digits()))
	b.WriteString("&period=")
	b.WriteString(strconv.FormatInt(t.period(), 10))

	return b.String(), nil
}

// queryEscape escapes s for a query value, with spaces as %20: the Key URI
// format asks for it and some apps show a literal "+".
func queryEscape(s string) string {
	return strings.ReplaceAll(url.QueryEscape(s), "+", "%20")
}
