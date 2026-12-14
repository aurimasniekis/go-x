package anthropic

import (
	"context"
	"encoding/json"
	"fmt"
	"io"

	"github.com/aurimasniekis/go-x/llm/core"
)

type wireUsage struct {
	InputTokens              *int64 `json:"input_tokens"`
	OutputTokens             *int64 `json:"output_tokens"`
	CacheCreationInputTokens *int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     *int64 `json:"cache_read_input_tokens"`
}

// usage converts reported counters. Categories the API did not send stay
// nil. Anthropic's input count excludes cache tokens and its output count
// includes thinking tokens.
func (u *wireUsage) usage() (core.Usage, bool) {
	if u == nil {
		return core.Usage{}, false
	}
	out := core.Usage{
		Input: u.InputTokens, Output: u.OutputTokens,
		CacheRead: u.CacheReadInputTokens, CacheWrite: u.CacheCreationInputTokens,
	}
	if out.Input == nil && out.Output == nil && out.CacheRead == nil && out.CacheWrite == nil {
		return core.Usage{}, false
	}
	out.OutputIncludesReasoning = true
	return out, true
}

type wireMessageResponse struct {
	ID           string            `json:"id"`
	Model        string            `json:"model"`
	Content      []json.RawMessage `json:"content"`
	StopReason   string            `json:"stop_reason"`
	StopSequence string            `json:"stop_sequence"`
	Usage        *wireUsage        `json:"usage"`
}

type wireContentBlock struct {
	Type      string          `json:"type"`
	Text      string          `json:"text"`
	Thinking  string          `json:"thinking"`
	Signature string          `json:"signature"`
	Data      string          `json:"data"`
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Input     json.RawMessage `json:"input"`
}

// stopReason maps the API's stop_reason.
func stopReason(s string) core.StopReason {
	switch s {
	case "end_turn":
		return core.StopEndTurn
	case "max_tokens", "model_context_window_exceeded":
		return core.StopMaxTokens
	case "stop_sequence":
		return core.StopSequence
	case "tool_use":
		return core.StopToolUse
	case "pause_turn":
		return core.StopPause
	case "refusal":
		return core.StopRefusal
	}
	return core.StopUnknown
}

// blockParts converts one complete content block to parts. Blocks of a
// type this package does not model become sealed parts holding the block's
// JSON, so they can be replayed.
func blockParts(raw json.RawMessage) ([]core.Part, error) {
	var b wireContentBlock
	if err := json.Unmarshal(raw, &b); err != nil {
		return nil, fmt.Errorf("decoding content block: %w", err)
	}
	switch b.Type {
	case "text":
		return []core.Part{core.Text(b.Text)}, nil
	case "thinking":
		parts := []core.Part{{Kind: core.PartReasoning, Reasoning: &core.ReasoningText{Text: b.Thinking}}}
		if b.Signature != "" {
			parts = append(parts, signaturePart(b.Signature))
		}
		return parts, nil
	case "redacted_thinking":
		return []core.Part{redactedPart(b.Data)}, nil
	case "tool_use":
		input := b.Input
		if len(input) == 0 {
			input = json.RawMessage("{}")
		}
		return []core.Part{core.ToolCallPart(b.ID, b.Name, input)}, nil
	}
	return []core.Part{rawBlockPart(b.Type, raw)}, nil
}

func signaturePart(sig string) core.Part {
	return core.Part{Kind: core.PartSealed, Sealed: &core.Sealed{Family: family, Type: sealedSignature, Data: sig}}
}

func redactedPart(data string) core.Part {
	return core.Part{Kind: core.PartSealed, Sealed: &core.Sealed{Family: family, Type: sealedRedacted, Data: data}}
}

func rawBlockPart(typ string, raw json.RawMessage) core.Part {
	return core.Part{Kind: core.PartSealed, Sealed: &core.Sealed{Family: family, Type: typ, Data: string(raw)}}
}

// Generate sends req as a non-streaming call and returns the complete
// reply. Request validation failures are [*core.Error] of kind
// invalid_request; a feature the API cannot carry fails with
// [*core.LossError] unless req.AllowLosses is set. Failures of the call
// are [*core.Error]; see the package documentation. Response.Raw holds the
// response body.
func (c *Client) Generate(ctx context.Context, req *core.Request) (*core.Response, error) {
	body, losses, err := c.prepare(ctx, req, false)
	if err != nil {
		return nil, err
	}
	resp, key, err := c.open(ctx, "POST", "/v1/messages", body, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxBodySize+1))
	if err != nil {
		e := c.transportError(ctx, err, key)
		e.Executed = true
		return nil, e
	}
	if len(data) > maxBodySize {
		return nil, &core.Error{Kind: core.ErrorKindProtocol, Provider: c.name, Executed: true, Message: "response body too large"}
	}
	var mr wireMessageResponse
	if err := json.Unmarshal(data, &mr); err != nil {
		return nil, &core.Error{Kind: core.ErrorKindProtocol, Provider: c.name, Executed: true, Message: "malformed response body", Err: err}
	}
	out := &core.Response{
		ID: mr.ID, Model: mr.Model, Stop: stopReason(mr.StopReason), StopSequence: mr.StopSequence,
		Losses: losses, RateLimits: rateLimits(resp.Header), Raw: json.RawMessage(data),
	}
	for _, blk := range mr.Content {
		parts, err := blockParts(blk)
		if err != nil {
			return nil, &core.Error{Kind: core.ErrorKindProtocol, Provider: c.name, Executed: true, Message: "malformed response content", Err: err}
		}
		out.Parts = append(out.Parts, parts...)
	}
	if u, ok := mr.Usage.usage(); ok {
		out.Usage = u
	}
	return out, nil
}
