package openaichat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/aurimasniekis/go-x/llm/core"
)

// wireUsage is the "usage" object, including the cache and reasoning
// details several servers add.
type wireUsage struct {
	PromptTokens        *int64 `json:"prompt_tokens"`
	CompletionTokens    *int64 `json:"completion_tokens"`
	PromptCacheHit      *int64 `json:"prompt_cache_hit_tokens"`
	PromptTokensDetails *struct {
		CachedTokens     *int64 `json:"cached_tokens"`
		CacheWriteTokens *int64 `json:"cache_write_tokens"`
	} `json:"prompt_tokens_details"`
	CompletionTokensDetails *struct {
		ReasoningTokens *int64 `json:"reasoning_tokens"`
	} `json:"completion_tokens_details"`
}

// usage converts to [core.Usage]; categories the server did not send stay
// nil. OpenAI-style counts include cached and reasoning tokens.
func (u *wireUsage) usage() core.Usage {
	if u == nil {
		return core.Usage{}
	}
	out := core.Usage{Input: u.PromptTokens, Output: u.CompletionTokens, CacheRead: u.PromptCacheHit}
	if d := u.PromptTokensDetails; d != nil {
		if d.CachedTokens != nil {
			out.CacheRead = d.CachedTokens
		}
		out.CacheWrite = d.CacheWriteTokens
	}
	if d := u.CompletionTokensDetails; d != nil {
		out.Reasoning = d.ReasoningTokens
	}
	if out != (core.Usage{}) {
		out.InputIncludesCache, out.OutputIncludesReasoning = true, true
	}
	return out
}

// wireDelta is a response message, whole (non-streaming) or partial.
type wireDelta struct {
	Content          json.RawMessage `json:"content"`
	ReasoningContent string          `json:"reasoning_content"`
	Reasoning        string          `json:"reasoning"`
	Refusal          string          `json:"refusal"`
	ToolCalls        []wireToolCall  `json:"tool_calls"`
}

func (d *wireDelta) thought() string { return firstNonEmpty(d.ReasoningContent, d.Reasoning) }

// text returns the content as text: a JSON string, or the text parts of
// an array.
func (d *wireDelta) text() string {
	var s string
	if json.Unmarshal(d.Content, &s) == nil {
		return s
	}
	var parts []struct {
		Text string `json:"text"`
	}
	if json.Unmarshal(d.Content, &parts) != nil {
		return ""
	}
	var b strings.Builder
	for _, p := range parts {
		b.WriteString(p.Text)
	}
	return b.String()
}

type wireChoice struct {
	Index        int       `json:"index"`
	Message      wireDelta `json:"message"`
	Delta        wireDelta `json:"delta"`
	FinishReason *string   `json:"finish_reason"`
}

type wireResponse struct {
	ID      string          `json:"id"`
	Model   string          `json:"model"`
	Choices []wireChoice    `json:"choices"`
	Usage   *wireUsage      `json:"usage"`
	Error   json.RawMessage `json:"error"`
}

// stopFor maps a finish reason to a [core.StopReason].
func stopFor(finish string, tools, refusal bool) core.StopReason {
	switch finish {
	case "stop", "end_turn":
		switch {
		case tools:
			return core.StopToolUse
		case refusal:
			return core.StopRefusal
		}
		return core.StopEndTurn
	case "length", "max_tokens":
		return core.StopMaxTokens
	case "tool_calls", "function_call":
		return core.StopToolUse
	case "content_filter":
		return core.StopContentFilter
	case "insufficient_system_resource", "error":
		return core.StopError
	}
	return core.StopUnknown
}

// Generate sends req and returns the complete reply. It validates req
// first and returns errors of type [*core.Error], or [*core.LossError]
// when the request needs a feature the dialect cannot carry and
// [core.Request.AllowLosses] is not set. The response keeps the server's
// JSON in [core.Response.Raw] and records dropped or approximated request
// features in [core.Response.Losses]. It is safe for concurrent use.
func (c *Client) Generate(ctx context.Context, req *core.Request) (*core.Response, error) {
	if err := req.Validate(); err != nil {
		return nil, c.stamp(err)
	}
	body, losses, err := c.buildBody(req, false)
	if err != nil {
		return nil, c.stamp(err)
	}
	c.debug(ctx, "openaichat generate", slogModel(req.Model))
	resp, key, err := c.roundTrip(ctx, http.MethodPost, "/chat/completions", body, "application/json")
	if err != nil {
		return nil, err
	}
	defer closeBody(resp)
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBody+1))
	if err != nil {
		return nil, c.transportError(ctx, err, key)
	}
	if len(data) > maxResponseBody {
		return nil, &core.Error{Kind: core.ErrorKindProtocol, Provider: c.Name(), Executed: true, Message: "response body is too large"}
	}
	var w wireResponse
	if err := json.Unmarshal(data, &w); err != nil {
		return nil, &core.Error{
			Kind: core.ErrorKindProtocol, Provider: c.Name(), Executed: true,
			Message: "the response is not valid JSON", Err: err,
		}
	}
	if len(w.Choices) == 0 {
		if len(w.Error) > 0 {
			return nil, c.bodyError(data, key)
		}
		return nil, &core.Error{Kind: core.ErrorKindProtocol, Provider: c.Name(), Executed: true, Message: "the response has no choices"}
	}
	out := &core.Response{
		ID: w.ID, Model: w.Model, Usage: w.Usage.usage(), Losses: losses,
		RateLimits: c.rateLimits(resp.Header), Raw: json.RawMessage(data),
	}
	ch := &w.Choices[0]
	m := &ch.Message
	if t := m.thought(); t != "" {
		out.Parts = append(out.Parts, core.Part{Kind: core.PartReasoning, Reasoning: &core.ReasoningText{Text: t}})
	}
	if t := m.text(); t != "" {
		out.Parts = append(out.Parts, core.Text(t))
	}
	if m.Refusal != "" {
		out.Parts = append(out.Parts, core.Part{Kind: core.PartRefusal, Text: m.Refusal})
	}
	for i, tc := range m.ToolCalls {
		id := tc.ID
		if id == "" {
			id = fmt.Sprintf("call_%d", i)
		}
		out.Parts = append(out.Parts, core.ToolCallPart(id, tc.Function.Name, json.RawMessage(tc.Function.Arguments)))
	}
	finish := ""
	if ch.FinishReason != nil {
		finish = *ch.FinishReason
	}
	out.Stop = stopFor(finish, len(m.ToolCalls) > 0, m.Refusal != "")
	return out, nil
}

// stamp sets the provider on a *core.Error that has none.
func (c *Client) stamp(err error) error {
	if ce, ok := errors.AsType[*core.Error](err); ok && ce.Provider == "" {
		cp := *ce
		cp.Provider = c.Name()
		return &cp
	}
	return err
}
