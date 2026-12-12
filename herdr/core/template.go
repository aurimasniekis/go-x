package core

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// Template is a herdr-core template: a file
// templates/NAME.md beside config.toml whose front matter says how to
// start an agent and whose body is its first message. "Run" with the
// template's name as the program starts it; see RunRequest.Argv.
type Template struct {
	// Name is the template's name: the file name without ".md". It is
	// written into the front matter for people; hc ignores it there.
	Name string
	// Description says what the template is for.
	Description string
	// Command is the shell command line that starts the agent. Required.
	Command string
	// ReadyWhenQuiet waits for the agent's output to settle before the
	// first message, for agents that do not report OSC 7501 status; the
	// default waits for the first status report.
	ReadyWhenQuiet bool
	// Submit and Stop override the keys that submit a message and stop
	// the agent.
	Submit string
	Stop   string
	// PasteGapMS overrides the pause between a paste and its submit, in
	// milliseconds.
	PasteGapMS *uint64
	// Body is the first message's instructions; the task given to Run
	// follows it.
	Body string
}

// ValidTemplateName reports whether name can name a template file: not
// empty, without '/', and not starting with '.'.
func ValidTemplateName(name string) bool {
	return name != "" && !strings.Contains(name, "/") && !strings.HasPrefix(name, ".")
}

// MarshalText returns the template file. The body's trailing blanks are
// dropped, as ParseTemplate drops them, and its "\r\n" line ends read
// back as "\n".
//
// Errors: ErrInvalid when Command is empty, or a front matter value
// holds a line break or leading or trailing blanks (they would not read
// back).
func (t Template) MarshalText() ([]byte, error) {
	if t.Command == "" {
		return nil, fmt.Errorf("core: template %q: %w: no command", t.Name, ErrInvalid)
	}
	var b strings.Builder
	b.WriteString("---\n")
	for _, kv := range [][2]string{
		{"name", t.Name},
		{"description", t.Description},
		{"command", t.Command},
		{"submit", t.Submit},
		{"stop", t.Stop},
	} {
		key, value := kv[0], kv[1]
		if value == "" {
			continue
		}
		if strings.Contains(value, "\n") || strings.TrimSpace(value) != value {
			return nil, fmt.Errorf("core: template %q: %w: %s must be one line without surrounding blanks", t.Name, ErrInvalid, key)
		}
		fmt.Fprintf(&b, "%s: %s\n", key, value)
	}
	if t.ReadyWhenQuiet {
		b.WriteString("ready: quiet\n")
	}
	if t.PasteGapMS != nil {
		fmt.Fprintf(&b, "paste_gap_ms: %d\n", *t.PasteGapMS)
	}
	b.WriteString("---\n")
	if body := strings.TrimRightFunc(t.Body, unicode.IsSpace); body != "" {
		b.WriteString(body)
		b.WriteByte('\n')
	}
	return []byte(b.String()), nil
}

// ParseTemplate parses a template file as hc does: "---" front matter of
// "key: value" lines, closed by "---", then the body. Unknown keys and
// the name key are ignored; Name is set from name.
//
// Errors: ErrInvalid when the front matter is missing or never closes,
// a line is not "key: value", paste_gap_ms is not a number, or there is
// no command.
func ParseTemplate(name string, text []byte) (Template, error) {
	invalid := func(why string) (Template, error) {
		return Template{}, fmt.Errorf("core: template %q: %w: %s", name, ErrInvalid, why)
	}
	s := strings.ReplaceAll(string(text), "\r\n", "\n")
	rest, ok := strings.CutPrefix(s, "---\n")
	if !ok {
		return invalid("no front matter (start the file with ---)")
	}
	front, body, ok := strings.Cut(rest, "\n---")
	if !ok {
		return invalid("front matter never closes (---)")
	}
	t := Template{Name: name, Body: strings.TrimRightFunc(strings.TrimPrefix(body, "\n"), unicode.IsSpace)}
	for line := range strings.Lines(front) {
		line = strings.TrimSuffix(line, "\n")
		if strings.TrimSpace(line) == "" {
			continue
		}
		key, value, ok := strings.Cut(line, ":")
		if !ok {
			return invalid(fmt.Sprintf("not `key: value`: %q", line))
		}
		value = strings.TrimSpace(value)
		switch strings.TrimSpace(key) {
		case "description":
			t.Description = value
		case "command":
			t.Command = value
		case "ready":
			t.ReadyWhenQuiet = value == "quiet"
		case "submit":
			t.Submit = value
		case "stop":
			t.Stop = value
		case "paste_gap_ms":
			n, err := strconv.ParseUint(strings.TrimPrefix(value, "+"), 10, 64)
			if err != nil {
				return invalid("paste_gap_ms must be a number")
			}
			t.PasteGapMS = &n
		}
	}
	if t.Command == "" {
		return invalid("no command")
	}
	return t, nil
}
