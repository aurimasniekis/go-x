package sshkey

import (
	"fmt"
	"strings"
	"unicode"

	"golang.org/x/crypto/ssh"
)

// Default [Limits] values, used for zero fields.
const (
	// DefaultMaxLines is the entry limit [ParseKnownHosts] applies when
	// [Limits.MaxLines] is zero.
	DefaultMaxLines = 32
	// DefaultMaxBytes is the size limit [ParseKnownHosts] applies when
	// [Limits.MaxBytes] is zero.
	DefaultMaxBytes = 16 << 10
)

// Limits bounds untrusted known_hosts text. The zero value applies
// [DefaultMaxLines] and [DefaultMaxBytes]; a negative field means no limit.
type Limits struct {
	// MaxLines is the most entries allowed; empty lines and comments do
	// not count.
	MaxLines int
	// MaxBytes is the longest text allowed, in bytes.
	MaxBytes int
}

func (l Limits) lines() int {
	if l.MaxLines == 0 {
		return DefaultMaxLines
	}
	return l.MaxLines
}

func (l Limits) bytes() int {
	if l.MaxBytes == 0 {
		return DefaultMaxBytes
	}
	return l.MaxBytes
}

// HostKey is one known_hosts entry.
type HostKey struct {
	// Marker is "cert-authority", "revoked" or empty (without the "@" the
	// known_hosts file writes).
	Marker string
	// Hosts are the host patterns of the entry, hashed ("|1|...") or not.
	Hosts []string
	// Key is the host's public key.
	Key ssh.PublicKey
	// Comment is the text after the key, if any.
	Comment string
}

// Line formats the entry as a known_hosts line without a trailing newline.
// It returns the empty string when the entry cannot be written safely: no
// key, no hosts, a host pattern that is empty or holds whitespace, a comma
// or a control character, a marker other than "cert-authority" or
// "revoked", or a comment with a control character (line breaks included).
// That keeps text built from untrusted input from adding entries.
func (h HostKey) Line() string {
	if h.Key == nil || len(h.Hosts) == 0 || !validMarker(h.Marker) || hasControl(h.Comment) {
		return ""
	}
	for _, p := range h.Hosts {
		if !validHost(p) {
			return ""
		}
	}
	var sb strings.Builder
	if h.Marker != "" {
		sb.WriteString("@" + h.Marker + " ")
	}
	sb.WriteString(strings.Join(h.Hosts, ","))
	sb.WriteString(" ")
	sb.WriteString(strings.TrimSpace(string(ssh.MarshalAuthorizedKey(h.Key))))
	if h.Comment != "" {
		sb.WriteString(" " + h.Comment)
	}
	return sb.String()
}

func validMarker(m string) bool { return m == "" || m == "cert-authority" || m == "revoked" }

// validHost reports whether s is one non-empty host pattern with no
// whitespace, comma or control character.
func validHost(s string) bool {
	return s != "" && !strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) || r == ',' })
}

func hasControl(s string) bool { return strings.ContainsFunc(s, unicode.IsControl) }

// ParseKnownHosts parses known_hosts text, rejecting anything over lim.
// Empty lines and "#" comments are skipped; every other line must be a
// valid entry (markers such as @revoked are accepted). Empty text yields
// no entries and no error.
//
// It returns an error wrapping [ErrLimit] when the text is longer than
// lim.MaxBytes or has more than lim.MaxLines entries, and one wrapping
// [ErrKnownHosts] naming the line number for a malformed entry. The error
// never repeats the offending text. It is safe for concurrent use.
func ParseKnownHosts(text string, lim Limits) ([]HostKey, error) {
	if maxBytes := lim.bytes(); maxBytes > 0 && len(text) > maxBytes {
		return nil, fmt.Errorf("%w: longer than %d bytes", ErrLimit, maxBytes)
	}
	var out []HostKey
	for i, ln := range strings.Split(text, "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" || strings.HasPrefix(ln, "#") {
			continue
		}
		if maxLines := lim.lines(); maxLines > 0 && len(out) >= maxLines {
			return nil, fmt.Errorf("%w: more than %d entries", ErrLimit, maxLines)
		}
		marker, hosts, key, comment, _, err := ssh.ParseKnownHosts([]byte(ln))
		if err != nil {
			return nil, fmt.Errorf("%w: line %d (want hosts key-type base64-key)", ErrKnownHosts, i+1)
		}
		out = append(out, HostKey{Marker: marker, Hosts: hosts, Key: key, Comment: comment})
	}
	return out, nil
}
