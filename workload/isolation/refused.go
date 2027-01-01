package isolation

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"unicode"
)

// ErrRefused matches every [*RefusedError] with errors.Is.
var ErrRefused = errors.New("isolation: refused")

// Problem is one reason for a refusal.
type Problem struct {
	// Guarantee is empty when the problem is the platform itself.
	Guarantee Guarantee `json:"guarantee,omitempty"`
	Reason    string    `json:"reason"`
	Remedy    string    `json:"remedy"`
}

// RefusedError says why a workload must not run. [Report.Check] returns it,
// and so do platforms. Its JSON form is stable: the field names do not change
// and the problems keep the order of Check.
//
// Reason, Remedy and Detail are text for people. Branch on Guarantee.
type RefusedError struct {
	Platform string    `json:"platform"`
	Problems []Problem `json:"problems"`
}

// MarshalJSON encodes Problems as an array, also when there is none.
func (e RefusedError) MarshalJSON() ([]byte, error) {
	type plain RefusedError
	if e.Problems == nil {
		e.Problems = []Problem{}
	}
	data, err := json.Marshal(plain(e))
	if err != nil {
		return nil, fmt.Errorf("isolation: encode refusal: %w", err)
	}
	return data, nil
}

// oneLine replaces what could start a new line in a log.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == 0x2028 || r == 0x2029 {
			return ' '
		}
		return r
	}, s)
}

// Error lists every problem on one line: control characters and line
// separators in the texts become spaces.
func (e *RefusedError) Error() string {
	var b strings.Builder
	b.WriteString("isolation: refused")
	if e.Platform != "" {
		b.WriteString(" on " + e.Platform)
	}
	for i, p := range e.Problems {
		if i == 0 {
			b.WriteString(": ")
		} else {
			b.WriteString("; ")
		}
		name := string(p.Guarantee)
		if name == "" {
			name = "platform"
		}
		b.WriteString(name + " " + p.Reason + " (" + p.Remedy + ")")
	}
	return oneLine(b.String())
}

// Is reports whether target is [ErrRefused].
func (e *RefusedError) Is(target error) bool { return target == ErrRefused }
