package hooks

import (
	"encoding/json"
	"math"
	"strings"
	"unicode"
	"unicode/utf8"
)

// maxField is the longest string a sanitizer keeps, in bytes.
const maxField = 512

// StatusSnapshot is the allowlisted part of the JSON Claude Code feeds a
// status line command. Nothing else (paths to transcripts, prompts, raw
// workspace data) is carried over.
type StatusSnapshot struct {
	SessionID string
	// Model is the model's display name, or its ID when there is none.
	Model   string
	CWD     string
	Version string
	// OutputStyle is the output style's name.
	OutputStyle string
	// CostUSD is the session's total cost.
	CostUSD float64
	// DurationMS is the session's wall-clock duration.
	DurationMS   int64
	LinesAdded   int
	LinesRemoved int
	// ContextUsedPercent is the context window usage, 0 to 100.
	ContextUsedPercent float64
}

// SanitizeStatus extracts a [StatusSnapshot] from the raw status line
// input. It reports false when raw is not a JSON object or has no
// session ID. Strings are cut to a bounded length and stripped of control
// characters; numbers are clamped to sane ranges. It never panics.
func SanitizeStatus(raw []byte) (StatusSnapshot, bool) {
	var in struct {
		SessionID string `json:"session_id"`
		CWD       string `json:"cwd"`
		Version   string `json:"version"`
		Model     struct {
			ID          string `json:"id"`
			DisplayName string `json:"display_name"`
		} `json:"model"`
		OutputStyle struct {
			Name string `json:"name"`
		} `json:"output_style"`
		Cost struct {
			USD          float64 `json:"total_cost_usd"`
			DurationMS   int64   `json:"total_duration_ms"`
			LinesAdded   int     `json:"total_lines_added"`
			LinesRemoved int     `json:"total_lines_removed"`
		} `json:"cost"`
		Context struct {
			Used float64 `json:"used_percentage"`
		} `json:"context_window"`
	}
	if err := json.Unmarshal(raw, &in); err != nil {
		return StatusSnapshot{}, false
	}
	s := StatusSnapshot{
		SessionID:          clean(in.SessionID),
		Model:              clean(in.Model.DisplayName),
		CWD:                clean(in.CWD),
		Version:            clean(in.Version),
		OutputStyle:        clean(in.OutputStyle.Name),
		CostUSD:            clampF(in.Cost.USD, 0, 1e9),
		DurationMS:         max(in.Cost.DurationMS, 0),
		LinesAdded:         max(in.Cost.LinesAdded, 0),
		LinesRemoved:       max(in.Cost.LinesRemoved, 0),
		ContextUsedPercent: clampF(in.Context.Used, 0, 100),
	}
	if s.Model == "" {
		s.Model = clean(in.Model.ID)
	}
	if s.SessionID == "" {
		return StatusSnapshot{}, false
	}
	return s, true
}

// StopFailure describes a turn that ended in an API error (the StopFailure
// hook event).
type StopFailure struct {
	// Error is the error kind, such as "rate_limit".
	Error     string
	SessionID string
}

// SanitizeStopFailure extracts a [StopFailure] from the raw hook input. It
// reports false when raw is not a StopFailure event with an error. Strings
// are cut and stripped like [SanitizeStatus] does.
func SanitizeStopFailure(raw []byte) (StopFailure, bool) {
	var in struct {
		Event     string `json:"hook_event_name"`
		SessionID string `json:"session_id"`
		Error     string `json:"error"`
	}
	if err := json.Unmarshal(raw, &in); err != nil || in.Event != string(HookStopFailure) {
		return StopFailure{}, false
	}
	f := StopFailure{Error: clean(in.Error), SessionID: clean(in.SessionID)}
	return f, f.Error != ""
}

// clean drops control and format (bidi, zero-width) characters, trims space and cuts s to maxField bytes
// on a rune boundary.
func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || r == utf8.RuneError {
			return -1
		}
		return r
	}, s)
	s = strings.TrimSpace(s)
	if len(s) > maxField {
		s = s[:maxField]
		for !utf8.ValidString(s) {
			s = s[:len(s)-1]
		}
	}
	return s
}

// clampF limits v to [lo, hi]; NaN becomes lo.
func clampF(v, lo, hi float64) float64 {
	if math.IsNaN(v) {
		return lo
	}
	return min(max(v, lo), hi)
}
