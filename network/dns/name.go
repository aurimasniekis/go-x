package dns

import "strings"

const (
	maxNameLen  = 253
	maxLabelLen = 63
)

// normalizeName lowers a name without its trailing dot. It reports false unless
// every label is 1 to 63 ASCII letters, digits, hyphens or underscores.
func normalizeName(name string) (string, bool) {
	for label := range strings.SplitSeq(name, ".") {
		if label == "" || len(label) > maxLabelLen {
			return "", false
		}

		for i := range len(label) {
			switch c := label[i]; {
			case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '-', c == '_':
			default:
				return "", false
			}
		}
	}

	return strings.ToLower(name), true
}

// servedName reports whether a normalized name is passed to the handler.
func servedName(name string) bool {
	return strings.Contains(name, ".") && !isReverse(name)
}

func isReverse(name string) bool {
	for _, zone := range []string{"in-addr.arpa", "ip6.arpa"} {
		if name == zone || strings.HasSuffix(name, "."+zone) {
			return true
		}
	}

	return false
}
