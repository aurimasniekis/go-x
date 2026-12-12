// Package frontmatter writes Markdown files with a YAML frontmatter
// block, as Claude Code reads for agents, skills, commands, output
// styles and rules.
//
// Values are written as JSON, one key per line. JSON scalars,
// arrays and objects are valid YAML 1.2 flow values, so the output needs
// no YAML library, quotes every string safely and is deterministic.
// Parsing is out of scope.
package frontmatter

import (
	"bytes"
	"errors"
	"fmt"
	"strings"

	"github.com/aurimasniekis/go-x/claude/settings/internal/jsonobj"
)

// ErrKey reports a key that is not letters, digits, '_' and '-'.
var ErrKey = errors.New("frontmatter: invalid key")

// Field is one frontmatter entry.
type Field struct {
	Key   string
	Value any
}

// Render returns the frontmatter block for fields, in order, followed by
// body. With no fields it returns body alone, unless body itself starts
// with "---", which would be read as frontmatter: then an empty block
// comes first. A non-empty body that does not end in a newline gets one.
//
// It returns an error wrapping [ErrKey] for an invalid key, or the JSON
// encoding error of a value.
func Render(fields []Field, body string) ([]byte, error) {
	if body != "" && !strings.HasSuffix(body, "\n") {
		body += "\n"
	}
	if len(fields) == 0 && !strings.HasPrefix(body, "---") {
		return []byte(body), nil
	}
	var buf bytes.Buffer
	buf.WriteString("---\n")
	for _, f := range fields {
		if !keyOK(f.Key) {
			return nil, fmt.Errorf("%w: %q", ErrKey, f.Key)
		}
		v, err := jsonobj.Encode(f.Value)
		if err != nil {
			return nil, fmt.Errorf("frontmatter: %s: %w", f.Key, err)
		}
		buf.WriteString(f.Key)
		buf.WriteString(": ")
		buf.Write(v)
		buf.WriteByte('\n')
	}
	buf.WriteString("---\n")
	buf.WriteString(body)
	return buf.Bytes(), nil
}

// keyOK reports whether k is a non-empty run of letters, digits, '_'
// and '-'.
func keyOK(k string) bool {
	if k == "" {
		return false
	}
	for _, r := range k {
		if (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && r != '_' && r != '-' {
			return false
		}
	}
	return true
}
