package core

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// StopReason says why generation ended.
type StopReason string

// The stop reasons.
const (
	// StopEndTurn: the model finished its turn.
	StopEndTurn StopReason = "end_turn"
	// StopMaxTokens: the output limit was reached.
	StopMaxTokens StopReason = "max_tokens"
	// StopSequence: a stop sequence was produced; see
	// [Response.StopSequence].
	StopSequence StopReason = "stop_sequence"
	// StopToolUse: the model wants tool calls run.
	StopToolUse StopReason = "tool_use"
	// StopContentFilter: a safety system cut the output.
	StopContentFilter StopReason = "content_filter"
	// StopRefusal: the model refused.
	StopRefusal StopReason = "refusal"
	// StopPause: the provider paused a long turn; send it back to
	// continue.
	StopPause StopReason = "pause_turn"
	// StopError: generation failed midway.
	StopError StopReason = "error"
	// StopUnknown: the provider gave a reason this package does not know,
	// or none.
	StopUnknown StopReason = "unknown"
)

// Usage is the token usage of a call. A nil category was not reported by
// the provider, which differs from zero. The zero Usage reports nothing.
type Usage struct {
	// Input is the input token count.
	Input *int64 `json:"input,omitempty"`
	// Output is the output token count.
	Output *int64 `json:"output,omitempty"`
	// CacheRead is the number of input tokens read from the prompt cache.
	CacheRead *int64 `json:"cache_read,omitempty"`
	// CacheWrite is the number of input tokens written to the prompt
	// cache.
	CacheWrite *int64 `json:"cache_write,omitempty"`
	// Reasoning is the number of reasoning tokens.
	Reasoning *int64 `json:"reasoning,omitempty"`
	// InputIncludesCache is true when Input already counts CacheRead and
	// CacheWrite (OpenAI, Gemini) and false when they are extra
	// (Anthropic).
	InputIncludesCache bool `json:"input_includes_cache,omitempty"`
	// OutputIncludesReasoning is true when Output already counts
	// Reasoning.
	OutputIncludesReasoning bool `json:"output_includes_reasoning,omitempty"`
}

// Int64 returns a pointer to n, for building [Usage] values.
func Int64(n int64) *int64 { return new(n) }

// UncachedInput returns the input tokens that were neither read from nor
// written to the cache, or nil when Input is unknown.
func (u Usage) UncachedInput() *int64 {
	if u.Input == nil {
		return nil
	}
	n := *u.Input
	if u.InputIncludesCache {
		n -= val(u.CacheRead) + val(u.CacheWrite)
		n = max(n, 0)
	}
	return &n
}

// Merge returns u updated with every category reported by o. Providers
// send usage cumulatively, so a later report replaces an earlier one
// category by category; the flags come from o when o reports anything.
func (u Usage) Merge(o Usage) Usage {
	pick := func(a, b *int64) *int64 {
		if b != nil {
			return b
		}
		return a
	}
	reported := o.Input != nil || o.Output != nil || o.CacheRead != nil || o.CacheWrite != nil || o.Reasoning != nil
	out := Usage{
		Input:                   pick(u.Input, o.Input),
		Output:                  pick(u.Output, o.Output),
		CacheRead:               pick(u.CacheRead, o.CacheRead),
		CacheWrite:              pick(u.CacheWrite, o.CacheWrite),
		Reasoning:               pick(u.Reasoning, o.Reasoning),
		InputIncludesCache:      u.InputIncludesCache,
		OutputIncludesReasoning: u.OutputIncludesReasoning,
	}
	if reported {
		out.InputIncludesCache = o.InputIncludesCache
		out.OutputIncludesReasoning = o.OutputIncludesReasoning
	}
	return out
}

func val(p *int64) int64 {
	if p == nil {
		return 0
	}
	return *p
}

// RateLimits are the rate-limit figures a provider sent in response
// headers. Nil fields were not sent.
type RateLimits struct {
	// RequestsLimit, RequestsRemaining and RequestsReset describe the
	// request-count window.
	RequestsLimit     *int64     `json:"requests_limit,omitempty"`
	RequestsRemaining *int64     `json:"requests_remaining,omitempty"`
	RequestsReset     *time.Time `json:"requests_reset,omitempty"`
	// TokensLimit, TokensRemaining and TokensReset describe the
	// token-count window.
	TokensLimit     *int64     `json:"tokens_limit,omitempty"`
	TokensRemaining *int64     `json:"tokens_remaining,omitempty"`
	TokensReset     *time.Time `json:"tokens_reset,omitempty"`
}

// Response is a complete model reply, from Generate or [Collect]. After a
// provider returns it, treat it as read-only unless you own it.
type Response struct {
	// ID is the provider's response ID.
	ID string `json:"id,omitempty"`
	// Model is the model that answered, which may be more specific than
	// the one requested.
	Model string `json:"model,omitempty"`
	// Parts is the output in order: text, tool calls, reasoning, sealed
	// state and refusals.
	Parts []Part `json:"parts"`
	// Stop says why generation ended.
	Stop StopReason `json:"stop"`
	// StopSequence is the stop sequence hit, when Stop is
	// [StopSequence].
	StopSequence string `json:"stop_sequence,omitempty"`
	// Usage is the token usage.
	Usage Usage `json:"usage"`
	// Losses lists request features the provider carried approximately
	// or dropped.
	Losses []Loss `json:"losses,omitempty"`
	// RateLimits holds parsed rate-limit headers, when sent.
	RateLimits *RateLimits `json:"rate_limits,omitempty"`
	// Raw is the provider's response body, when the adapter keeps it, so
	// fields this package does not model stay reachable.
	Raw json.RawMessage `json:"raw,omitempty"`
}

// Text returns the concatenation of the response's [PartText] parts.
func (r *Response) Text() string {
	var b strings.Builder
	for _, p := range r.Parts {
		if p.Kind == PartText {
			b.WriteString(p.Text)
		}
	}
	return b.String()
}

// ToolCalls returns the response's tool calls in order.
func (r *Response) ToolCalls() []ToolCall {
	var calls []ToolCall
	for _, p := range r.Parts {
		if p.Kind == PartToolCall && p.ToolCall != nil {
			calls = append(calls, *p.ToolCall)
		}
	}
	return calls
}

// Message returns the response as an assistant [Message], ready to be
// appended to the history of the next request. Sealed and reasoning parts
// are included so providers can verify them.
func (r *Response) Message() Message {
	return Message{Role: RoleAssistant, Parts: append([]Part(nil), r.Parts...)}
}

// ErrNoText is returned by [DecodeJSON] when the response has no text.
var ErrNoText = errors.New("core: response has no text")

// DecodeJSON decodes the response text, as produced under
// [FormatJSONSchema] or [FormatJSONObject], into a T. A reply wrapped in a
// Markdown code fence is unwrapped first. It returns [ErrNoText] for an
// empty reply.
func DecodeJSON[T any](r *Response) (T, error) {
	var v T
	s := strings.TrimSpace(r.Text())
	if s == "" {
		return v, ErrNoText
	}
	s = unfence(s)
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		return v, fmt.Errorf("core: decoding response JSON: %w", err)
	}
	return v, nil
}

func unfence(s string) string {
	if !strings.HasPrefix(s, "```") || !strings.HasSuffix(s, "```") || len(s) < 6 {
		return s
	}
	s = s[3 : len(s)-3]
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		s = s[i+1:]
	}
	return strings.TrimSpace(s)
}
