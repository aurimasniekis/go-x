package openairesponses

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/aurimasniekis/go-x/llm/core"
)

// builder accumulates the losses found while translating one request.
type builder struct {
	stateless bool
	losses    []core.Loss
	items     []any
}

func (b *builder) lose(feature string, sev core.Severity, format string, args ...any) {
	b.losses = append(b.losses, core.Loss{Feature: feature, Severity: sev, Detail: fmt.Sprintf(format, args...)})
}

// buildBody translates req into the JSON body of POST /responses and the
// losses found on the way.
func (c *Client) buildBody(req *core.Request, stream bool) ([]byte, []core.Loss, error) {
	b := &builder{stateless: c.stateless}
	body := map[string]any{"model": req.Model}

	if ins := b.instructions(req.System); ins != "" {
		body["instructions"] = ins
	}
	for _, m := range req.Messages {
		b.message(m)
	}
	if b.items == nil {
		b.items = []any{}
	}
	body["input"] = b.items

	if len(req.Tools) > 0 {
		body["tools"] = b.tools(req.Tools)
	}
	if tc := req.ToolChoice; tc != nil {
		switch tc.Mode {
		case core.ToolChoiceAuto, core.ToolChoiceNone, core.ToolChoiceRequired:
			body["tool_choice"] = string(tc.Mode)
		case core.ToolChoiceTool:
			body["tool_choice"] = map[string]any{"type": "function", "name": tc.Name}
		}
	}
	if req.ParallelToolCalls != nil {
		body["parallel_tool_calls"] = *req.ParallelToolCalls
	}
	if req.MaxOutputTokens != nil {
		body["max_output_tokens"] = *req.MaxOutputTokens
	}
	if req.Temperature != nil {
		body["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		body["top_p"] = *req.TopP
	}
	if req.TopK != nil {
		b.lose("top_k", core.SeverityDrop, "the Responses API has no top_k; it was not sent")
	}
	if req.Seed != nil {
		b.lose("seed", core.SeverityDrop, "the Responses API has no seed; it was not sent")
	}
	if len(req.Stop) > 0 {
		b.lose("stop", core.SeverityReject, "the Responses API has no stop sequences")
	}
	if f := b.format(req.ResponseFormat); f != nil {
		body["text"] = map[string]any{"format": f}
	}
	if r, include := b.reasoning(req.Reasoning); r != nil {
		body["reasoning"] = r
		if include {
			body["include"] = []string{"reasoning.encrypted_content"}
		}
	}
	if req.CacheKey != "" {
		body["prompt_cache_key"] = req.CacheKey
	}
	if req.ServiceTier != "" {
		body["service_tier"] = req.ServiceTier
	}
	if req.User != "" {
		body["user"] = req.User
	}
	if len(req.Metadata) > 0 {
		body["metadata"] = req.Metadata
	}
	if c.stateless {
		body["store"] = false
	}
	if stream {
		body["stream"] = true
	}
	for k, v := range req.Extra {
		body[k] = v
	}

	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(body); err != nil {
		return nil, nil, &core.Error{Kind: core.ErrorKindInvalidRequest, Provider: c.name, Message: "request is not encodable as JSON", Err: err}
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), b.losses, nil
}

// instructions folds the system parts into the "instructions" string.
func (b *builder) instructions(parts []core.Part) string {
	var texts []string
	for _, p := range parts {
		if p.Kind != core.PartText {
			b.lose("system."+string(p.Kind), core.SeverityDrop, "only text is allowed in instructions; a %s part was dropped", p.Kind)
			continue
		}
		texts = append(texts, p.Text)
	}
	return strings.Join(texts, "\n\n")
}

func (b *builder) tools(tools []core.Tool) []any {
	out := make([]any, 0, len(tools))
	for _, t := range tools {
		if t.Kind == core.ToolBuiltin {
			if len(t.Raw) == 0 {
				b.lose("tool."+t.Name, core.SeverityDrop, "built-in tool without a Raw definition was dropped")
				continue
			}
			out = append(out, t.Raw)
			continue
		}
		params := t.Parameters
		if len(params) == 0 {
			params = json.RawMessage(`{"type":"object","properties":{}}`)
		}
		def := map[string]any{"type": "function", "name": t.Name, "parameters": params, "strict": t.Strict}
		if t.Description != "" {
			def["description"] = t.Description
		}
		out = append(out, def)
	}
	return out
}

func (b *builder) format(f *core.ResponseFormat) map[string]any {
	if f == nil {
		return nil
	}
	switch f.Kind {
	case core.FormatText:
		return map[string]any{"type": "text"}
	case core.FormatJSONObject:
		return map[string]any{"type": "json_object"}
	case core.FormatJSONSchema:
		name := f.Name
		if name == "" {
			name = "response"
		}
		schema := f.Schema
		if len(schema) == 0 {
			schema = json.RawMessage("{}")
		}
		return map[string]any{"type": "json_schema", "name": name, "schema": schema, "strict": f.Strict}
	}
	b.lose("response_format", core.SeverityDrop, "unknown response format %q was dropped", f.Kind)
	return nil
}

// reasoning maps the neutral reasoning config; include says whether
// encrypted reasoning content must be requested.
func (b *builder) reasoning(rc *core.ReasoningConfig) (map[string]any, bool) {
	if rc == nil {
		return nil, false
	}
	out := map[string]any{}
	effort := string(rc.Effort)
	switch {
	case effort == "" && rc.BudgetTokens != nil:
		switch n := *rc.BudgetTokens; {
		case n <= 1024:
			effort = "low"
		case n <= 8192:
			effort = "medium"
		default:
			effort = "high"
		}
		b.lose("reasoning.budget_tokens", core.SeverityApproximate,
			"the Responses API takes an effort, not a budget; %d tokens became %q", *rc.BudgetTokens, effort)
	case effort == "" && rc.Enabled != nil && !*rc.Enabled:
		effort = "none"
	}
	if effort != "" {
		out["effort"] = effort
	}
	if rc.Summary {
		out["summary"] = "auto"
	}
	if rc.Adaptive {
		b.lose("reasoning.adaptive", core.SeverityApproximate, "the Responses API has no adaptive mode; the model's default effort applies")
	}
	disabled := effort == "none" || (rc.Enabled != nil && !*rc.Enabled)
	include := rc.IncludeEncrypted || (b.stateless && !disabled)
	if len(out) == 0 && !include {
		return nil, false
	}
	return out, include
}

// message appends the items for one message.
func (b *builder) message(m core.Message) {
	role := string(m.Role)
	if m.Role == core.RoleTool {
		role = string(core.RoleUser)
	}
	assistant := m.Role == core.RoleAssistant
	var content []any
	flush := func() {
		if len(content) > 0 {
			b.items = append(b.items, map[string]any{"type": "message", "role": role, "content": content})
			content = nil
		}
	}
	for _, p := range m.Parts {
		switch p.Kind {
		case core.PartText:
			if assistant {
				content = append(content, map[string]any{"type": "output_text", "text": p.Text})
			} else {
				content = append(content, map[string]any{"type": "input_text", "text": p.Text})
			}
		case core.PartRefusal:
			if assistant {
				content = append(content, map[string]any{"type": "refusal", "refusal": p.Text})
			} else {
				b.lose("refusal", core.SeverityDrop, "a refusal part outside an assistant message was dropped")
			}
		case core.PartImage, core.PartDocument:
			if assistant {
				b.lose(string(p.Kind), core.SeverityDrop, "a %s part in an assistant message was dropped", p.Kind)
				continue
			}
			if item := b.media(p); item != nil {
				content = append(content, item)
			}
		case core.PartToolCall:
			flush()
			if p.ToolCall == nil {
				continue
			}
			args := string(p.ToolCall.Arguments)
			if strings.TrimSpace(args) == "" {
				args = "{}"
			}
			b.items = append(b.items, map[string]any{
				"type": "function_call", "call_id": p.ToolCall.ID, "name": p.ToolCall.Name, "arguments": args,
			})
		case core.PartToolResult:
			flush()
			if p.ToolResult != nil {
				b.items = append(b.items, map[string]any{
					"type": "function_call_output", "call_id": p.ToolResult.CallID, "output": b.toolOutput(p.ToolResult),
				})
			}
		case core.PartReasoning:
			// Visible reasoning is for display; the sealed item replays it.
		case core.PartSealed:
			flush()
			b.sealed(p.Sealed)
		}
	}
	flush()
}

// media converts an image or document part to an input content item.
func (b *builder) media(p core.Part) map[string]any {
	m := p.Media
	if m == nil {
		b.lose(string(p.Kind), core.SeverityDrop, "a %s part without media was dropped", p.Kind)
		return nil
	}
	if p.Kind == core.PartImage {
		item := map[string]any{"type": "input_image", "detail": "auto"}
		switch {
		case len(m.Data) > 0:
			item["image_url"] = dataURL(m.MIME, m.Data)
		case m.URL != "":
			item["image_url"] = m.URL
		case m.FileID != "":
			item["file_id"] = m.FileID
		default:
			b.lose("image", core.SeverityDrop, "an image with no data, URL or file ID was dropped")
			return nil
		}
		return item
	}
	item := map[string]any{"type": "input_file"}
	switch {
	case len(m.Data) > 0:
		item["file_data"] = dataURL(m.MIME, m.Data)
		item["filename"] = cmpOr(m.Title, "document")
	case m.URL != "":
		item["file_url"] = m.URL
	case m.FileID != "":
		item["file_id"] = m.FileID
	default:
		b.lose("document", core.SeverityDrop, "a document with no data, URL or file ID was dropped")
		return nil
	}
	return item
}

func cmpOr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func dataURL(mime string, data []byte) string {
	if mime == "" {
		mime = "application/octet-stream"
	}
	return "data:" + mime + ";base64," + base64.StdEncoding.EncodeToString(data)
}

// toolOutput is the "output" of a function_call_output: a string for text
// only results, a list of content items when images or documents appear.
func (b *builder) toolOutput(r *core.ToolResult) any {
	var texts []string
	var rich []any
	plain := true
	for _, p := range r.Content {
		switch p.Kind {
		case core.PartText:
			texts = append(texts, p.Text)
			rich = append(rich, map[string]any{"type": "input_text", "text": p.Text})
		case core.PartImage, core.PartDocument:
			plain = false
			if item := b.media(p); item != nil {
				rich = append(rich, item)
			}
		default:
			b.lose("tool_result."+string(p.Kind), core.SeverityDrop, "a %s part in a tool result was dropped", p.Kind)
		}
	}
	if plain {
		return strings.Join(texts, "\n")
	}
	return rich
}

// sealed replays state this adapter produced, and drops anything else.
func (b *builder) sealed(s *core.Sealed) {
	if s == nil {
		return
	}
	if s.Family != Family {
		b.lose("sealed", core.SeverityDrop, "sealed state of family %q cannot be replayed to the Responses API and was dropped", s.Family)
		return
	}
	var probe struct {
		Type    string `json:"type"`
		Content string `json:"encrypted_content"`
	}
	if err := json.Unmarshal([]byte(s.Data), &probe); err != nil {
		b.lose("sealed", core.SeverityDrop, "sealed state of type %q is not a JSON item and was dropped", s.Type)
		return
	}
	if probe.Type == "reasoning" && b.stateless && probe.Content == "" {
		b.lose("sealed.reasoning", core.SeverityReject, "a reasoning item without encrypted content cannot be replayed in stateless mode; configure Request.Reasoning on the first call so encrypted content is requested, or use WithStateless(false)")
		return
	}
	b.items = append(b.items, json.RawMessage(s.Data))
}
