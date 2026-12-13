package openairesponses

import (
	"encoding/json"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/redact"
)

// flexString decodes a JSON string, number or null as a string; some
// compatible servers send numeric error codes.
type flexString string

// UnmarshalJSON implements json.Unmarshaler.
func (f *flexString) UnmarshalJSON(b []byte) error {
	s := strings.TrimSpace(string(b))
	switch {
	case s == "null":
		*f = ""
	case strings.HasPrefix(s, "\""):
		var v string
		if err := json.Unmarshal(b, &v); err != nil {
			return fmt.Errorf("openairesponses: decoding string: %w", err)
		}
		*f = flexString(v)
	default:
		*f = flexString(s)
	}
	return nil
}

type wireError struct {
	Type    flexString `json:"type"`
	Code    flexString `json:"code"`
	Message flexString `json:"message"`
}

type wireUsage struct {
	InputTokens        *int64 `json:"input_tokens"`
	OutputTokens       *int64 `json:"output_tokens"`
	InputTokensDetails *struct {
		CachedTokens *int64 `json:"cached_tokens"`
	} `json:"input_tokens_details"`
	OutputTokensDetails *struct {
		ReasoningTokens *int64 `json:"reasoning_tokens"`
	} `json:"output_tokens_details"`
}

// usage converts the wire usage; categories the server did not send stay
// nil. OpenAI counts cached tokens inside the input and reasoning tokens
// inside the output.
func (u *wireUsage) usage() *core.Usage {
	if u == nil {
		return nil
	}
	out := core.Usage{Input: u.InputTokens, Output: u.OutputTokens}
	if d := u.InputTokensDetails; d != nil {
		out.CacheRead = d.CachedTokens
	}
	if d := u.OutputTokensDetails; d != nil {
		out.Reasoning = d.ReasoningTokens
	}
	if out.Input == nil && out.Output == nil && out.CacheRead == nil && out.Reasoning == nil {
		return nil
	}
	out.InputIncludesCache = true
	out.OutputIncludesReasoning = true
	return &out
}

type wireResponse struct {
	ID                string            `json:"id"`
	Model             string            `json:"model"`
	Status            string            `json:"status"`
	Output            []json.RawMessage `json:"output"`
	Usage             *wireUsage        `json:"usage"`
	Error             *wireError        `json:"error"`
	IncompleteDetails *struct {
		Reason string `json:"reason"`
	} `json:"incomplete_details"`
}

type wireItem struct {
	Type             string          `json:"type"`
	ID               string          `json:"id"`
	CallID           string          `json:"call_id"`
	Name             string          `json:"name"`
	Arguments        json.RawMessage `json:"arguments"`
	EncryptedContent string          `json:"encrypted_content"`
	Content          []struct {
		Type    string `json:"type"`
		Text    string `json:"text"`
		Refusal string `json:"refusal"`
	} `json:"content"`
	Summary []struct {
		Text string `json:"text"`
	} `json:"summary"`
}

// argString returns a function call's arguments as the text the model
// wrote: servers send a JSON string, a few send the object itself.
func argString(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	if raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return s
		}
	}
	return string(raw)
}

func (it *wireItem) toolCall() core.ToolCall {
	id := it.CallID
	if id == "" {
		id = it.ID
	}
	return core.ToolCall{ID: id, Name: it.Name, Arguments: json.RawMessage(argString(it.Arguments))}
}

func sealedPart(typ string, raw json.RawMessage) core.Part {
	return core.Part{Kind: core.PartSealed, Sealed: &core.Sealed{Family: Family, Type: typ, Data: string(raw)}}
}

// flags notes what a reply contained, to pick the stop reason.
type flags struct {
	call, refusal, text bool
}

// itemParts converts one output item of a complete response into parts.
func itemParts(raw json.RawMessage, fl *flags) []core.Part {
	var it wireItem
	if err := json.Unmarshal(raw, &it); err != nil {
		return []core.Part{sealedPart("unknown", raw)}
	}
	switch it.Type {
	case "message":
		var parts []core.Part
		for _, c := range it.Content {
			switch c.Type {
			case "output_text":
				parts = append(parts, core.Text(c.Text))
				fl.text = true
			case "refusal":
				parts = append(parts, core.Part{Kind: core.PartRefusal, Text: c.Refusal})
				fl.refusal = true
			}
		}
		return parts
	case "function_call":
		fl.call = true
		call := it.toolCall()
		return []core.Part{{Kind: core.PartToolCall, ToolCall: &call}}
	case "reasoning":
		var parts []core.Part
		for _, s := range it.Summary {
			parts = append(parts, core.Part{Kind: core.PartReasoning, Reasoning: &core.ReasoningText{Text: s.Text, Summary: true}})
		}
		for _, c := range it.Content {
			if c.Type == "reasoning_text" {
				parts = append(parts, core.Part{Kind: core.PartReasoning, Reasoning: &core.ReasoningText{Text: c.Text}})
			}
		}
		return append(parts, sealedPart("reasoning", raw))
	default:
		// Hosted tools and anything newer: kept whole so it replays.
		return []core.Part{sealedPart(it.Type, raw)}
	}
}

// stopReason picks the neutral stop reason of a finished response.
func stopReason(status, incomplete string, fl flags) core.StopReason {
	if status == "incomplete" {
		switch incomplete {
		case "max_output_tokens":
			return core.StopMaxTokens
		case "content_filter":
			return core.StopContentFilter
		default:
			return core.StopUnknown
		}
	}
	switch {
	case fl.call:
		return core.StopToolUse
	case fl.refusal && !fl.text:
		return core.StopRefusal
	default:
		return core.StopEndTurn
	}
}

// parseResponse converts a non-streaming reply body.
func (c *Client) parseResponse(key string, data []byte) (*core.Response, error) {
	var w wireResponse
	if err := json.Unmarshal(data, &w); err != nil {
		return nil, &core.Error{
			Kind: core.ErrorKindProtocol, Provider: c.name, Executed: true,
			Message: "reply is not a valid response object", Err: scrubbed{err: err, key: redact.NewSecret(key)},
		}
	}
	switch w.Status {
	case "failed":
		return nil, c.failedError(key, w.Error)
	case "completed", "incomplete":
	default:
		return nil, &core.Error{
			Kind: core.ErrorKindProtocol, Provider: c.name, Executed: true,
			Message: "reply has status " + strconv.Quote(w.Status) + " instead of completed",
		}
	}
	var fl flags
	out := &core.Response{ID: w.ID, Model: w.Model, Raw: append(json.RawMessage(nil), data...)}
	for _, item := range w.Output {
		out.Parts = append(out.Parts, itemParts(item, &fl)...)
	}
	reason := ""
	if w.IncompleteDetails != nil {
		reason = w.IncompleteDetails.Reason
	}
	out.Stop = stopReason(w.Status, reason, fl)
	if u := w.Usage.usage(); u != nil {
		out.Usage = *u
	}
	return out, nil
}

// parseRateLimits reads the x-ratelimit-* headers; nil when none is
// present. Reset values are durations such as "1s" or "6m0s".
func parseRateLimits(h interface{ Get(string) string }, now time.Time) *core.RateLimits {
	var rl core.RateLimits
	found := false
	num := func(name string) *int64 {
		v := h.Get(name)
		if v == "" {
			return nil
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return nil
		}
		found = true
		return &n
	}
	reset := func(name string) *time.Time {
		v := h.Get(name)
		if v == "" {
			return nil
		}
		d, err := time.ParseDuration(v)
		if err != nil || d < 0 {
			return nil
		}
		found = true
		t := now.Add(d)
		return &t
	}
	rl.RequestsLimit = num("x-ratelimit-limit-requests")
	rl.RequestsRemaining = num("x-ratelimit-remaining-requests")
	rl.RequestsReset = reset("x-ratelimit-reset-requests")
	rl.TokensLimit = num("x-ratelimit-limit-tokens")
	rl.TokensRemaining = num("x-ratelimit-remaining-tokens")
	rl.TokensReset = reset("x-ratelimit-reset-tokens")
	if !found {
		return nil
	}
	return &rl
}
