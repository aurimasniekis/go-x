package isolation

import (
	"errors"
	"strings"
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

// Error lists every problem on one line.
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
	return b.String()
}

// Is reports whether target is [ErrRefused].
func (e *RefusedError) Is(target error) bool { return target == ErrRefused }
