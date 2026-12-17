package transcript

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// Record is one decoded transcript line. Only an allowlisted subset of
// the line is decoded; Raw holds the complete original line for anything
// else. Fields that a record does not carry are zero.
//
// Fields of an unexpected JSON type (a string where a number is expected,
// say) read as zero; the record is still yielded. Lines that are not a
// JSON object are skipped by the scanner.
//
// A Record is plain data. Raw is owned by the record and is not reused by
// the scanner.
type Record struct {
	// Type is the record type, such as "user", "assistant" or "system".
	Type string
	// UUID and ParentUUID identify the record and the one it follows.
	UUID       string
	ParentUUID string
	// SessionID is the session the record belongs to.
	SessionID string
	// Timestamp is the record's RFC 3339 time as written; see [Record.Time].
	Timestamp string
	// Message is the conversation message of a "user" or "assistant"
	// record.
	Message *Message
	// APIError is the error class of a failed API call, such as
	// "usage_limit_reached"; IsAPIErrorMessage marks the synthetic
	// assistant record Claude Code writes for it. Unverified: these field
	// names (apiError, isApiErrorMessage) are not checked against real
	// transcripts; a missing field is simply zero.
	APIError          string
	IsAPIErrorMessage bool
	// RateLimitType and ResetsAt describe a usage limit: which window was
	// exhausted and when it resets. ResetsAt is nil when unknown.
	// Unverified: the field names rateLimitType and resetsAt are guesses.
	RateLimitType string
	ResetsAt      *time.Time
	// UsageLimitNote is a limit marker on a meta record: "wrap_up" while
	// Claude finishes on a grace allowance.
	UsageLimitNote string
	// Origin says what produced the record, for example an
	// "auto-continuation" after a limit.
	Origin *Origin
	// CostUSD is Claude's own cumulative cost estimate when the record
	// carries one (totalCostUSD, assumed to be a running total), and
	// UnknownModelCost whether it could not price a model. The latter reads
	// hasUnknownModelCost, as written by Claude Code 2.1.351, and the older
	// name unknownModelCost.
	CostUSD          *float64
	UnknownModelCost bool
	// ModelUsage is the per-model totals of a "cost-state" record, keyed by
	// model name. It is nil on every other record and on a cost-state
	// record with no models.
	ModelUsage map[string]ModelUsage

	// Offset is the byte offset of the start of the line in the
	// transcript, and Size its length including the newline. The next
	// line starts at Offset+Size.
	Offset int64
	Size   int64
	// Raw is the complete line without its newline.
	Raw json.RawMessage
}

// Message is the message of a "user" or "assistant" record.
type Message struct {
	// ID is the API message ID. Assistant records repeat while a message
	// streams, all with the same ID.
	ID    string
	Role  string
	Model string
	// StopReason is why the model stopped, empty while streaming.
	StopReason string
	// Content is the raw content: a JSON string or an array of blocks.
	Content json.RawMessage
	// Usage is the token usage reported so far for the message, or nil.
	Usage *TokenCounts
}

// TokenCounts is a token usage tally.
type TokenCounts struct {
	Input         int64 `json:"input"`
	Output        int64 `json:"output"`
	CacheCreation int64 `json:"cacheCreation"`
	CacheRead     int64 `json:"cacheRead"`
}

// Total returns the sum of all four counts.
func (c TokenCounts) Total() int64 {
	return c.Input + c.Output + c.CacheCreation + c.CacheRead
}

// Add returns the counts of c and o added together.
func (c TokenCounts) Add(o TokenCounts) TokenCounts {
	return TokenCounts{
		Input:         c.Input + o.Input,
		Output:        c.Output + o.Output,
		CacheCreation: c.CacheCreation + o.CacheCreation,
		CacheRead:     c.CacheRead + o.CacheRead,
	}
}

// ModelUsage is one model's totals in a "cost-state" record. Claude Code
// writes them late and they can include requests that have no assistant
// record, so they can differ from the tokens folded from messages.
type ModelUsage struct {
	// Tokens holds the input, output and cache token totals.
	Tokens TokenCounts `json:"tokens"`
	// Thinking is the thinking token total (thinkingTokens).
	Thinking int64 `json:"thinking"`
	// CostUSD is the model's cost in US dollars (costUSD).
	CostUSD float64 `json:"costUSD"`
}

// Origin says where a record came from.
type Origin struct {
	// Kind is the producer, such as "auto-continuation".
	Kind string
}

// Time parses [Record.Timestamp]. ok is false when it is empty or not
// RFC 3339.
func (r Record) Time() (t time.Time, ok bool) {
	if r.Timestamp == "" {
		return time.Time{}, false
	}
	t, err := time.Parse(time.RFC3339Nano, r.Timestamp)
	return t, err == nil
}

// Text returns the text of the message: the content itself when it is a
// string, otherwise the "text" blocks of the content joined by newlines.
// Anything else yields "".
func (m *Message) Text() string {
	if m == nil || len(m.Content) == 0 {
		return ""
	}
	var s string
	if json.Unmarshal(m.Content, &s) == nil {
		return s
	}
	var blocks []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	}
	if json.Unmarshal(m.Content, &blocks) != nil {
		return ""
	}
	var parts []string
	for _, b := range blocks {
		if b.Type == "text" && b.Text != "" {
			parts = append(parts, b.Text)
		}
	}
	return strings.Join(parts, "\n")
}

// wireRecord is the allowlisted subset of a transcript line. Every
// field is decoded leniently: a field of an unexpected type reads as
// zero instead of dropping the whole record, because the transcript
// format is not documented and may drift.
type wireRecord struct {
	Type              lenStr          `json:"type"`
	UUID              lenStr          `json:"uuid"`
	ParentUUID        lenStr          `json:"parentUuid"`
	SessionID         lenStr          `json:"sessionId"`
	Timestamp         lenStr          `json:"timestamp"`
	Message           json.RawMessage `json:"message"`
	APIError          lenStr          `json:"apiError"`
	IsAPIErrorMessage lenBool         `json:"isApiErrorMessage"`
	RateLimitType     lenStr          `json:"rateLimitType"`
	ResetsAt          json.RawMessage `json:"resetsAt"`
	UsageLimitNote    lenStr          `json:"usageLimitNote"`
	Origin            json.RawMessage `json:"origin"`
	TotalCostUSD      json.RawMessage `json:"totalCostUSD"`
	UnknownModelCost  lenBool         `json:"unknownModelCost"`
	HasUnknownCost    lenBool         `json:"hasUnknownModelCost"`
	ModelUsage        json.RawMessage `json:"modelUsage"`
}

type wireModelUsage struct {
	Input         lenInt   `json:"inputTokens"`
	Output        lenInt   `json:"outputTokens"`
	Thinking      lenInt   `json:"thinkingTokens"`
	CacheCreation lenInt   `json:"cacheCreationInputTokens"`
	CacheRead     lenInt   `json:"cacheReadInputTokens"`
	CostUSD       lenFloat `json:"costUSD"`
}

type wireMessage struct {
	ID         lenStr          `json:"id"`
	Role       lenStr          `json:"role"`
	Model      lenStr          `json:"model"`
	StopReason lenStr          `json:"stop_reason"`
	Content    json.RawMessage `json:"content"`
	Usage      json.RawMessage `json:"usage"`
}

type wireUsage struct {
	Input         lenInt `json:"input_tokens"`
	Output        lenInt `json:"output_tokens"`
	CacheCreation lenInt `json:"cache_creation_input_tokens"`
	CacheRead     lenInt `json:"cache_read_input_tokens"`
}

type wireOrigin struct {
	Kind lenStr `json:"kind"`
}

// Lenient scalar types: a value of another JSON type decodes as zero and
// is not an error.
type (
	lenStr   string
	lenBool  bool
	lenInt   int64
	lenFloat float64
)

// UnmarshalJSON accepts any non-negative finite JSON number and ignores
// any other type.
func (v *lenFloat) UnmarshalJSON(b []byte) error {
	var f float64
	if json.Unmarshal(b, &f) == nil && f >= 0 {
		*v = lenFloat(f)
	}
	return nil
}

// UnmarshalJSON reads a string and ignores any other type.
func (v *lenStr) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*v = lenStr(s)
	}
	return nil
}

// UnmarshalJSON reads a bool and ignores any other type.
func (v *lenBool) UnmarshalJSON(b []byte) error {
	var x bool
	if json.Unmarshal(b, &x) == nil {
		*v = lenBool(x)
	}
	return nil
}

// UnmarshalJSON accepts any non-negative JSON number that fits an int64
// and truncates a fraction (5.0 and 5.5 both read as 5).
func (v *lenInt) UnmarshalJSON(b []byte) error {
	var f float64
	if json.Unmarshal(b, &f) == nil && f >= 0 && f < 1<<63 {
		*v = lenInt(f)
	}
	return nil
}

var errNotObject = errors.New("transcript: decode record: not a JSON object")

// decode turns one line into a Record. It fails when the line is not a
// JSON object. Fields of an unexpected type read as zero.
func decode(line []byte) (Record, error) {
	var w wireRecord
	if err := json.Unmarshal(line, &w); err != nil {
		return Record{}, fmt.Errorf("transcript: decode record: %w", err)
	}
	if t := bytes.TrimSpace(line); len(t) == 0 || t[0] != '{' { // null decodes without error
		return Record{}, errNotObject
	}
	r := Record{
		Type:              string(w.Type),
		UUID:              string(w.UUID),
		ParentUUID:        string(w.ParentUUID),
		SessionID:         string(w.SessionID),
		Timestamp:         string(w.Timestamp),
		APIError:          string(w.APIError),
		IsAPIErrorMessage: bool(w.IsAPIErrorMessage),
		RateLimitType:     string(w.RateLimitType),
		ResetsAt:          parseReset(w.ResetsAt),
		UsageLimitNote:    string(w.UsageLimitNote),
		UnknownModelCost:  bool(w.UnknownModelCost || w.HasUnknownCost),
		ModelUsage:        decodeModelUsage(w.ModelUsage),
		Raw:               json.RawMessage(line),
	}
	var cost float64
	if len(w.TotalCostUSD) > 0 && json.Unmarshal(w.TotalCostUSD, &cost) == nil && w.TotalCostUSD[0] != 'n' {
		r.CostUSD = &cost
	}
	var o wireOrigin
	if len(w.Origin) > 0 && w.Origin[0] == '"' { // a bare string is read as the kind
		var k lenStr
		_ = k.UnmarshalJSON(w.Origin)
		o.Kind = k
		r.Origin = &Origin{Kind: string(o.Kind)}
	} else if len(w.Origin) > 0 && w.Origin[0] == '{' && json.Unmarshal(w.Origin, &o) == nil {
		r.Origin = &Origin{Kind: string(o.Kind)}
	}
	if len(w.Message) > 0 && w.Message[0] == '{' {
		var m wireMessage
		if json.Unmarshal(w.Message, &m) == nil {
			r.Message = &Message{ID: string(m.ID), Role: string(m.Role), Model: string(m.Model), StopReason: string(m.StopReason), Content: m.Content}
			if len(m.Usage) > 0 && m.Usage[0] == '{' {
				var u wireUsage
				if json.Unmarshal(m.Usage, &u) == nil {
					r.Message.Usage = &TokenCounts{
						Input: int64(u.Input), Output: int64(u.Output),
						CacheCreation: int64(u.CacheCreation), CacheRead: int64(u.CacheRead),
					}
				}
			}
		}
	}
	return r, nil
}

// decodeModelUsage reads the modelUsage object of a cost-state record. An
// entry that is not an object, and fields of an unexpected type, read as
// zero. It returns nil for anything but a non-empty object.
func decodeModelUsage(raw json.RawMessage) map[string]ModelUsage {
	if len(raw) == 0 || raw[0] != '{' {
		return nil
	}
	var m map[string]json.RawMessage
	if json.Unmarshal(raw, &m) != nil || len(m) == 0 {
		return nil
	}
	out := make(map[string]ModelUsage, len(m))
	for name, v := range m {
		var w wireModelUsage
		if len(v) > 0 && v[0] == '{' {
			_ = json.Unmarshal(v, &w)
		}
		out[name] = ModelUsage{
			Tokens: TokenCounts{
				Input: int64(w.Input), Output: int64(w.Output),
				CacheCreation: int64(w.CacheCreation), CacheRead: int64(w.CacheRead),
			},
			Thinking: int64(w.Thinking),
			CostUSD:  float64(w.CostUSD),
		}
	}
	return out
}

// parseReset reads a reset time written as Unix seconds, Unix
// milliseconds or an RFC 3339 string. It returns nil for anything else.
func parseReset(raw json.RawMessage) *time.Time {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		t, err := time.Parse(time.RFC3339Nano, s)
		if err != nil {
			return nil
		}
		return &t
	}
	var f float64
	if json.Unmarshal(raw, &f) != nil || f <= 0 {
		return nil
	}
	const maxSeconds = 253402300799 // year 9999
	if f >= 1e3*maxSeconds {
		return nil
	}
	const msThreshold = 1e11 // seconds up to year 5138, milliseconds from 1973
	var t time.Time
	if f >= msThreshold {
		t = time.UnixMilli(int64(f)).UTC()
	} else {
		t = time.Unix(int64(f), 0).UTC()
	}
	return &t
}
