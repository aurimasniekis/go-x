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
	var top map[string]json.RawMessage
	if err := json.Unmarshal(raw, &top); err != nil || top == nil {
		return StatusSnapshot{}, false
	}
	// Each field is decoded on its own and a field of the wrong type is
	// treated as absent, so one odd value does not drop the snapshot.
	model := jsonObject(top["model"])
	cost := jsonObject(top["cost"])
	s := StatusSnapshot{
		SessionID:          clean(jsonString(top["session_id"])),
		Model:              clean(jsonString(model["display_name"])),
		CWD:                clean(jsonString(top["cwd"])),
		Version:            clean(jsonString(top["version"])),
		OutputStyle:        clean(jsonString(jsonObject(top["output_style"])["name"])),
		CostUSD:            clampF(jsonNumber(cost["total_cost_usd"]), 0, 1e9),
		DurationMS:         int64(clampF(jsonNumber(cost["total_duration_ms"]), 0, 1e15)),
		LinesAdded:         int(clampF(jsonNumber(cost["total_lines_added"]), 0, 1e9)),
		LinesRemoved:       int(clampF(jsonNumber(cost["total_lines_removed"]), 0, 1e9)),
		ContextUsedPercent: clampF(jsonNumber(jsonObject(top["context_window"])["used_percentage"]), 0, 100),
	}
	if s.Model == "" {
		s.Model = clean(jsonString(model["id"]))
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

// clean drops control, format (bidi, zero-width) and line or paragraph separator characters, trims space and cuts s to maxField bytes
// on a rune boundary.
func clean(s string) string {
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Zl, r) || unicode.Is(unicode.Zp, r) || r == utf8.RuneError {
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

// jsonObject decodes raw as an object; anything else gives nil.
func jsonObject(raw json.RawMessage) map[string]json.RawMessage {
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil {
		return nil
	}
	return m
}

// jsonString decodes raw as a string; anything else gives "".
func jsonString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

// jsonNumber decodes raw as a number; anything else gives 0.
func jsonNumber(raw json.RawMessage) float64 {
	var f float64
	if json.Unmarshal(raw, &f) != nil {
		return 0
	}
	return f
}
