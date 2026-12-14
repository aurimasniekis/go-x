package gitexec

import (
	"fmt"
	"regexp"
	"strings"
)

// credInURL matches the user information of a URL inside free text
// (scheme://user:password@host). It is greedy up to the last "@" before the
// next "/" or white space, so a password that contains "@" is removed whole.
var credInURL = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://)[^/\s]+@`)

// urlQuery matches a URL's query string or fragment (signed links,
// access_token) inside free text.
var urlQuery = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^\s'"?#]*)[?#][^\s'"]*`)

// redactText removes credentials from the URLs in a message. An SSH user
// name without a password (ssh://git@host) is not a credential and stays.
func redactText(s string) string {
	s = urlQuery.ReplaceAllString(s, "$1")
	return credInURL.ReplaceAllStringFunc(s, func(m string) string {
		sub := credInURL.FindStringSubmatch(m)
		if !strings.Contains(m[len(sub[1]):], ":") && strings.HasPrefix(strings.ToLower(sub[1]), "ssh") {
			return m
		}
		return sub[1]
	})
}

// clipMiddle shortens s to about n bytes, keeping a quarter from the start
// and the rest from the end (where the cause is) and marking the cut. It
// never splits a UTF-8 character.
func clipMiddle(s string, n int) string {
	if len(s) <= n {
		return s
	}
	head := n / 4
	tail := n - head
	marker := fmt.Sprintf("\n[… %d bytes cut …]\n", len(s)-head-tail)
	return strings.ToValidUTF8(s[:head], "") + marker + strings.ToValidUTF8(s[len(s)-tail:], "")
}
