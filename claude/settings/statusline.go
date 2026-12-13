package settings

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/aurimasniekis/go-x/claude/settings/internal/jsonobj"
)

// StatusLine is the statusLine (or subagentStatusLine) setting: a command
// whose output Claude Code shows below the prompt.
//
// Keys without a typed field round-trip through Extra. Not safe for
// concurrent mutation.
type StatusLine struct {
	// Type must be "command"; an empty Type is written as "command".
	Type string `json:"type"`
	// Command is the shell command that renders the line. Required.
	// Quote arguments with [ShellQuote].
	Command string `json:"command"`
	// Padding is the horizontal spacing in characters.
	Padding *int `json:"padding,omitempty"`
	// RefreshInterval re-runs the command every so many seconds; zero
	// means only on changes.
	RefreshInterval int `json:"refreshInterval,omitempty"`
	// HideVimModeIndicator hides the built-in vim mode indicator.
	HideVimModeIndicator bool `json:"hideVimModeIndicator,omitempty"`
	// Extra holds every other key as raw JSON.
	Extra map[string]json.RawMessage `json:"-"`
}

// Wrap returns a copy of l whose command runs wrapper with the original
// command as its last argument: "wrapper arg... 'original command'".
// Each wrapper element is quoted with [ShellQuote], so pass the program
// and its arguments separately. Use it to keep a profile's own status
// line while a launcher adds a layer around it. Wrapping twice nests the
// wrappers. Wrap on a nil l, with an empty wrapper, or on a status
// line with an empty Command (nothing to wrap) returns a copy of l
// unchanged.
func (l *StatusLine) Wrap(wrapper ...string) *StatusLine {
	c := l.clone()
	if c == nil || len(wrapper) == 0 || l.Command == "" {
		return c
	}
	q := make([]string, 0, len(wrapper)+1)
	for _, w := range wrapper {
		q = append(q, ShellQuote(w))
	}
	c.Command = strings.Join(append(q, ShellQuote(l.Command)), " ")
	return c
}

// MarshalJSON encodes l with sorted keys, Extra included. An empty Type
// is written as "command".
func (l StatusLine) MarshalJSON() ([]byte, error) {
	type plain StatusLine
	if l.Type == "" {
		l.Type = "command"
	}
	return jsonobj.Marshal((*plain)(&l), l.Extra)
}

// UnmarshalJSON decodes a status line object; unknown keys go to Extra.
// It returns an error wrapping [ErrSyntax] for malformed input.
func (l *StatusLine) UnmarshalJSON(data []byte) error {
	type plain StatusLine
	var v plain
	extra, err := jsonobj.Unmarshal(data, &v)
	if err != nil {
		return fmt.Errorf("%w: status line: %w", ErrSyntax, err)
	}
	v.Extra = extra
	*l = StatusLine(v)
	return nil
}

// validate reports problems with l at path at.
func (l *StatusLine) validate(ps *problems, at string) {
	if l == nil {
		return
	}
	if l.Type != "" && l.Type != "command" {
		ps.addf(field(at, "type"), ErrInvalid, "value %q, want \"command\"", l.Type)
	}
	if l.Command == "" {
		ps.addf(field(at, "command"), ErrInvalid, "command is required")
	}
	if l.Padding != nil && *l.Padding < 0 {
		ps.addf(field(at, "padding"), ErrInvalid, "negative padding %d", *l.Padding)
	}
	if l.RefreshInterval < 0 {
		ps.addf(field(at, "refreshInterval"), ErrInvalid, "negative interval %d", l.RefreshInterval)
	}
	checkExtra(ps, at, l.Extra, jsonobj.Keys[StatusLine](), nil)
}

// clone returns a deep copy of l.
func (l *StatusLine) clone() *StatusLine {
	if l == nil {
		return nil
	}
	c := *l
	if l.Padding != nil {
		c.Padding = new(*l.Padding)
	}
	c.Extra = jsonobj.Clone(l.Extra)
	return &c
}
