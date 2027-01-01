package credential

import (
	"encoding/base64"
	"errors"
	"net/http"
	"strings"
)

// The errors of the built-in schemes. They are reached through [ErrScheme] or
// [ErrUnavailable] and never quote the value.
var (
	errEmptySecret = errors.New("the secret is empty")
	errSecretBytes = errors.New("the secret has a control character")
	errUsername    = errors.New("the username has a colon or a control character")
	errHeaderName  = errors.New("not a usable header name")
)

// Bearer is the [Scheme] that sets "Authorization: Bearer <secret>". It fails
// on an empty secret and on one with a control character.
func Bearer(out *http.Request, m Material) error {
	return setHeader(out, "Authorization", "Bearer ", m)
}

// Basic is the [Scheme] that sets HTTP Basic authentication from
// [Material.Username], which may be empty, and the secret. It fails on an
// empty secret and on a username with a colon or a control character.
func Basic(out *http.Request, m Material) error {
	secret := m.Secret.Reveal()
	if secret == "" {
		return errEmptySecret
	}
	if strings.ContainsRune(m.Username, ':') || hasControl(m.Username) {
		return errUsername
	}
	if hasControl(secret) {
		return errSecretBytes
	}
	out.Header.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(m.Username+":"+secret)))
	return nil
}

// Header returns a [Scheme] that sets the header name to the secret, such as
// "X-Api-Key". The broker removes that header from the caller's request only
// because the scheme overwrites it; list headers that other bindings use with
// [WithCredentialHeaders]. The scheme fails for a name that is not a header
// token or is one the transport owns (Host, Content-Length,
// Transfer-Encoding, Connection, Trailer), and for an empty secret or one with
// a control character.
func Header(name string) Scheme {
	return func(out *http.Request, m Material) error {
		if !validHeaderName(name) {
			return errHeaderName
		}
		return setHeader(out, name, "", m)
	}
}

func setHeader(out *http.Request, name, prefix string, m Material) error {
	secret := m.Secret.Reveal()
	if secret == "" {
		return errEmptySecret
	}
	if hasControl(secret) {
		return errSecretBytes
	}
	out.Header.Set(name, prefix+secret)
	return nil
}

func hasControl(s string) bool {
	for i := range len(s) {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}

func validHeaderName(name string) bool {
	switch http.CanonicalHeaderKey(name) {
	case "", "Host", "Content-Length", "Transfer-Encoding", "Connection", "Trailer":
		return false
	}
	return isToken(name)
}

// isToken reports whether s, which is not empty, is an HTTP token.
func isToken(s string) bool {
	for i := range len(s) {
		c := s[i]
		if !isAlnum(c) && !strings.ContainsRune("!#$%&'*+-.^_`|~", rune(c)) {
			return false
		}
	}
	return true
}

func isAlnum(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9'
}
