package gitexec

import (
	"path"
	"regexp"
	"strings"
)

var reBranch = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._/-]{0,99}$`)

// ValidBranch reports whether s is a plain branch name that git accepts and
// that is safe to put on a command line: 1 to 100 characters of letters,
// digits, ".", "_", "-" and "/", starting with a letter or digit, with no
// "..", no "//", no trailing "/" or ".", and no path segment that starts
// with "." or ends with ".lock".
func ValidBranch(s string) bool {
	if !reBranch.MatchString(s) || strings.Contains(s, "..") || strings.Contains(s, "//") ||
		strings.HasSuffix(s, "/") || strings.HasSuffix(s, ".") {
		return false
	}
	for seg := range strings.SplitSeq(s, "/") {
		if strings.HasPrefix(seg, ".") || strings.HasSuffix(seg, ".lock") {
			return false
		}
	}
	return true
}

// ValidRelPath reports whether s is a clean relative path that stays inside
// the folder it is joined to: at most 256 bytes, slash-separated, not
// absolute, already cleaned (no ".", ".." or empty segments), without
// backslashes or control characters, and with no ".git" segment or segment
// that starts with "-".
func ValidRelPath(s string) bool {
	if s == "" || len(s) > 256 || path.IsAbs(s) || path.Clean(s) != s || s == "." || strings.Contains(s, "\\") {
		return false
	}
	if strings.IndexFunc(s, func(r rune) bool { return r < ' ' || r == 0x7f }) >= 0 {
		return false
	}
	for seg := range strings.SplitSeq(s, "/") {
		if seg == ".." || strings.EqualFold(seg, ".git") || strings.HasPrefix(seg, "-") {
			return false
		}
	}
	return true
}

// validRev reports whether s can be given to git as a revision or reference
// name: not empty, not option-like, no whitespace or control characters.
func validRev(s string) bool {
	return s != "" && s[0] != '-' && strings.IndexFunc(s, func(r rune) bool { return r <= ' ' || r == 0x7f }) < 0
}

// plainRef reports whether s is free of the characters that turn a name into
// a refspec pattern, range or revision expression.
func plainRef(s string) bool {
	return !strings.ContainsAny(s, "*:^~?[\\") && !strings.Contains(s, "..") && !strings.Contains(s, "@{") && !strings.HasSuffix(s, "/")
}

// isObjectID reports whether s is a full SHA-1 or SHA-256 object name.
func isObjectID(s string) bool {
	if len(s) != 40 && len(s) != 64 {
		return false
	}
	for _, c := range s {
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') {
			return false
		}
	}
	return true
}
