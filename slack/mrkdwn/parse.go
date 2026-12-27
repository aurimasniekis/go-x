package mrkdwn

import (
	"html"
	"regexp"
	"strings"

	"github.com/yuin/goldmark/util"
)

// entityRE matches an HTML character reference as CommonMark resolves them.
var entityRE = regexp.MustCompile(`^&(?:#[0-9]{1,7}|#[xX][0-9a-fA-F]{1,6}|[A-Za-z][A-Za-z0-9]{1,31});`)

// unescape resolves backslash escapes and character references in one pass, as CommonMark does for text.
func unescape(v []byte) string {
	if !strings.ContainsAny(string(v), `\&`) {
		return string(v)
	}
	var b strings.Builder
	for i := 0; i < len(v); i++ {
		switch c := v[i]; {
		case c == '\\' && i+1 < len(v) && util.IsPunct(v[i+1]):
			b.WriteByte(v[i+1])
			i++
		case c == '&':
			if m := entityRE.Find(v[i:]); m != nil {
				// A reference can name a control character, which clean removed from the source.
				r, _ := clean(html.UnescapeString(string(m)))
				b.WriteString(r)
				i += len(m) - 1
				continue
			}
			b.WriteByte(c)
		default:
			b.WriteByte(c)
		}
	}
	return strings.ToValidUTF8(b.String(), "�")
}
