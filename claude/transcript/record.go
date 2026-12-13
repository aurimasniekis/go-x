package transcript

import (
	"encoding/json"
	"fmt"
	"strings"
	"time"
)

// Record is one decoded transcript line. Only an allowlisted subset of
// the line is decoded; Raw holds the complete original line for anything
// else. Fields that a record does not carry are zero.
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
	// carries one, and UnknownModelCost whether it could not price a model.
	// Unverified: the field names totalCostUSD and unknownModelCost are
	// guesses, and totalCostUSD is assumed to be a running total.
	CostUSD          *float64
	UnknownModelCost bool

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
	Input         int64
	Output        int64
	CacheCreation int64
	CacheRead     int64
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

// wireRecord is the allowlisted subset of a transcript line.
type wireRecord struct {
	Type              string          `json:"type"`
	UUID              string          `json:"uuid"`
	ParentUUID        string          `json:"parentUuid"`
	SessionID         string          `json:"sessionId"`
	Timestamp         string          `json:"timestamp"`
	Message           *wireMessage    `json:"message"`
	APIError          string          `json:"apiError"`
	IsAPIErrorMessage bool            `json:"isApiErrorMessage"`
	RateLimitType     string          `json:"rateLimitType"`
	ResetsAt          json.RawMessage `json:"resetsAt"`
	UsageLimitNote    string          `json:"usageLimitNote"`
	Origin            *struct {
		Kind string `json:"kind"`
	} `json:"origin"`
	TotalCostUSD     *float64 `json:"totalCostUSD"`
	UnknownModelCost bool     `json:"unknownModelCost"`
}

type wireMessage struct {
	ID         string          `json:"id"`
	Role       string          `json:"role"`
	Model      string          `json:"model"`
	StopReason string          `json:"stop_reason"`
	Content    json.RawMessage `json:"content"`
	Usage      *struct {
		Input         int64 `json:"input_tokens"`
		Output        int64 `json:"output_tokens"`
		CacheCreation int64 `json:"cache_creation_input_tokens"`
		CacheRead     int64 `json:"cache_read_input_tokens"`
	} `json:"usage"`
}

// decode turns one line into a Record. It fails when the line is not a
// JSON object or a decoded field has the wrong type.
func decode(line []byte) (Record, error) {
	var w wireRecord
	if err := json.Unmarshal(line, &w); err != nil {
		return Record{}, fmt.Errorf("transcript: decode record: %w", err)
	}
	r := Record{
		Type:              w.Type,
		UUID:              w.UUID,
		ParentUUID:        w.ParentUUID,
		SessionID:         w.SessionID,
		Timestamp:         w.Timestamp,
		APIError:          w.APIError,
		IsAPIErrorMessage: w.IsAPIErrorMessage,
		RateLimitType:     w.RateLimitType,
		ResetsAt:          parseReset(w.ResetsAt),
		UsageLimitNote:    w.UsageLimitNote,
		CostUSD:           w.TotalCostUSD,
		UnknownModelCost:  w.UnknownModelCost,
		Raw:               json.RawMessage(line),
	}
	if w.Origin != nil {
		r.Origin = &Origin{Kind: w.Origin.Kind}
	}
	if m := w.Message; m != nil {
		r.Message = &Message{ID: m.ID, Role: m.Role, Model: m.Model, StopReason: m.StopReason, Content: m.Content}
		if m.Usage != nil {
			r.Message.Usage = &TokenCounts{
				Input: m.Usage.Input, Output: m.Usage.Output,
				CacheCreation: m.Usage.CacheCreation, CacheRead: m.Usage.CacheRead,
			}
		}
	}
	return r, nil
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
