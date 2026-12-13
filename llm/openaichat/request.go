package openaichat

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/aurimasniekis/go-x/llm/core"
)

// wireMessage is one entry of the "messages" array.
type wireMessage struct {
	Role       string          `json:"role"`
	Content    json.RawMessage `json:"content,omitempty"`
	ToolCalls  []wireToolCall  `json:"tool_calls,omitempty"`
	ToolCallID string          `json:"tool_call_id,omitempty"`

	// reasoning is replayed under reasoningField when both are set.
	reasoning      string
	reasoningField string
}

// MarshalJSON adds the dialect's reasoning history field.
func (m wireMessage) MarshalJSON() ([]byte, error) {
	type plain wireMessage
	data, err := json.Marshal(plain(m))
	if err != nil || m.reasoning == "" || m.reasoningField == "" {
		return data, err //nolint:wrapcheck // json errors are wrapped by the caller
	}
	field, err := json.Marshal(m.reasoningField)
	if err != nil {
		return nil, err //nolint:wrapcheck // see above
	}
	text, err := json.Marshal(m.reasoning)
	if err != nil {
		return nil, err //nolint:wrapcheck // see above
	}
	data = append(data[:len(data)-1], ',')
	data = append(data, field...)
	data = append(data, ':')
	data = append(data, text...)
	return append(data, '}'), nil
}

type wireToolCall struct {
	Index    *int         `json:"index,omitempty"`
	ID       string       `json:"id,omitempty"`
	Type     string       `json:"type,omitempty"`
	Function wireFunction `json:"function"`
}

type wireFunction struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments"`
}

type wireTool struct {
	Type     string `json:"type"`
	Function struct {
		Name        string          `json:"name"`
		Description string          `json:"description,omitempty"`
		Parameters  json.RawMessage `json:"parameters,omitempty"`
		Strict      bool            `json:"strict,omitempty"`
	} `json:"function"`
}

type contentPart struct {
	Type     string         `json:"type"`
	Text     string         `json:"text,omitempty"`
	ImageURL *imageURL      `json:"image_url,omitempty"`
	File     *fileReference `json:"file,omitempty"`
}

type imageURL struct {
	URL string `json:"url"`
}

type fileReference struct {
	Filename string `json:"filename,omitempty"`
	FileData string `json:"file_data,omitempty"`
	FileID   string `json:"file_id,omitempty"`
}

// builder translates one request. It collects the losses and the first
// structural error.
type builder struct {
	d      Dialect
	losses []core.Loss
	seen   map[string]bool
	err    error
}

func (b *builder) loss(feature, detail string, sev core.Severity) {
	k := feature + "|" + detail
	if b.seen[k] {
		return
	}
	if b.seen == nil {
		b.seen = map[string]bool{}
	}
	b.seen[k] = true
	b.losses = append(b.losses, core.Loss{Feature: feature, Detail: detail, Severity: sev})
}

func (b *builder) fail(format string, args ...any) {
	if b.err == nil {
		b.err = &core.Error{Kind: core.ErrorKindInvalidRequest, Provider: b.d.name(), Message: fmt.Sprintf(format, args...)}
	}
}

// buildBody translates req into the JSON body of a chat completion call. It
// returns the losses found, and an error for requests that cannot be
// sent: [*core.Error] of kind invalid_request for structural problems and
// [*core.LossError] when a reject-severity loss is not allowed.
func (c *Client) buildBody(req *core.Request, stream bool) ([]byte, []core.Loss, error) {
	b := &builder{d: c.dialect}
	f := map[string]any{"model": req.Model}
	f["messages"] = b.messages(req)
	if stream {
		f["stream"] = true
		if !b.d.NoStreamUsage {
			f["stream_options"] = map[string]any{"include_usage": true}
		}
	}
	b.tools(req, f)
	b.sampling(req, f)
	b.format(req, f)
	b.reasoning(req.Reasoning, f)
	b.hints(req, f)
	for k, v := range req.Extra {
		f[k] = v
	}
	if b.err != nil {
		return nil, nil, b.err
	}
	if err := core.CheckLosses(b.losses, req.AllowLosses); err != nil {
		return nil, b.losses, err
	}
	body, err := json.Marshal(f)
	if err != nil {
		return nil, nil, &core.Error{
			Kind: core.ErrorKindInvalidRequest, Provider: c.Name(),
			Message: "the request cannot be encoded as JSON", Err: err,
		}
	}
	return body, b.losses, nil
}

func (b *builder) role(r core.Role) string {
	if r == core.RoleDeveloper && b.d.DeveloperRole {
		return "developer"
	}
	if r == core.RoleDeveloper {
		return "system"
	}
	return string(r)
}

func (b *builder) messages(req *core.Request) []wireMessage {
	var out []wireMessage
	if len(req.System) > 0 {
		out = append(out, b.instruction(core.RoleSystem, req.System, "system"))
	}
	for _, m := range req.Messages {
		out = b.appendMessage(out, m)
	}
	return out
}

func rawString(s string) json.RawMessage {
	data, _ := json.Marshal(s) //nolint:errchkjson // marshaling a string cannot fail
	return data
}

// instruction builds a system or developer message from text parts.
func (b *builder) instruction(role core.Role, parts []core.Part, where string) wireMessage {
	var texts []string
	for _, p := range parts {
		switch p.Kind {
		case core.PartText, core.PartRefusal:
			texts = append(texts, p.Text)
		case core.PartImage, core.PartDocument, core.PartToolCall, core.PartToolResult, core.PartReasoning, core.PartSealed:
			b.loss(where+"."+string(p.Kind), "only text is sent in "+where+" messages", core.SeverityDrop)
		}
	}
	return wireMessage{Role: b.role(role), Content: rawString(strings.Join(texts, "\n\n"))}
}

func (b *builder) appendMessage(out []wireMessage, m core.Message) []wireMessage {
	var rest []core.Part
	for _, p := range m.Parts {
		if p.Kind == core.PartToolResult {
			out = append(out, b.toolResult(p.ToolResult))
			continue
		}
		rest = append(rest, p)
	}
	if len(rest) == 0 {
		return out
	}
	switch m.Role {
	case core.RoleSystem, core.RoleDeveloper:
		return append(out, b.instruction(m.Role, rest, "message"))
	case core.RoleAssistant:
		return append(out, b.assistant(rest))
	case core.RoleTool:
		b.loss("message.tool", "a tool message carries only tool results", core.SeverityDrop)
		return out
	case core.RoleUser:
		return append(out, b.user(rest))
	}
	b.fail("message has unknown role %q", m.Role)
	return out
}

func (b *builder) toolResult(r *core.ToolResult) wireMessage {
	var texts []string
	for _, p := range r.Content {
		switch p.Kind {
		case core.PartText, core.PartRefusal:
			texts = append(texts, p.Text)
		case core.PartImage, core.PartDocument, core.PartToolCall, core.PartToolResult, core.PartReasoning, core.PartSealed:
			b.loss("tool_result."+string(p.Kind), "Chat Completions tool results carry only text", core.SeverityDrop)
		}
	}
	if r.IsError {
		b.loss("tool_result.is_error", "Chat Completions has no error flag; the result text is sent unchanged", core.SeverityApproximate)
	}
	return wireMessage{Role: "tool", ToolCallID: r.CallID, Content: rawString(strings.Join(texts, "\n"))}
}

func (b *builder) assistant(parts []core.Part) wireMessage {
	m := wireMessage{Role: "assistant", reasoningField: b.d.ReasoningHistoryField}
	var text, thought strings.Builder
	for _, p := range parts {
		switch p.Kind {
		case core.PartText, core.PartRefusal:
			text.WriteString(p.Text)
		case core.PartReasoning:
			thought.WriteString(p.Reasoning.Text)
		case core.PartToolCall:
			args := string(p.ToolCall.Arguments)
			if strings.TrimSpace(args) == "" {
				args = "{}"
			}
			m.ToolCalls = append(m.ToolCalls, wireToolCall{
				ID: p.ToolCall.ID, Type: "function",
				Function: wireFunction{Name: p.ToolCall.Name, Arguments: args},
			})
		case core.PartSealed:
			b.loss("assistant.sealed", "sealed state of family "+p.Sealed.Family+" cannot be replayed to Chat Completions", core.SeverityDrop)
		case core.PartImage, core.PartDocument, core.PartToolResult:
			b.loss("assistant."+string(p.Kind), "assistant messages carry only text and tool calls", core.SeverityDrop)
		}
	}
	if text.Len() > 0 || len(m.ToolCalls) == 0 {
		m.Content = rawString(text.String())
	}
	m.reasoning = thought.String()
	if m.reasoning != "" && m.reasoningField == "" {
		b.loss("assistant.reasoning", "this dialect has no field that carries earlier reasoning text", core.SeverityDrop)
	}
	return m
}

func (b *builder) user(parts []core.Part) wireMessage {
	if len(parts) == 1 && (parts[0].Kind == core.PartText || parts[0].Kind == core.PartRefusal) {
		return wireMessage{Role: "user", Content: rawString(parts[0].Text)}
	}
	var cps []contentPart
	for _, p := range parts {
		switch p.Kind {
		case core.PartText, core.PartRefusal:
			cps = append(cps, contentPart{Type: "text", Text: p.Text})
		case core.PartImage:
			if u, ok := b.imageURL(p.Media); ok {
				cps = append(cps, contentPart{Type: "image_url", ImageURL: &imageURL{URL: u}})
			}
		case core.PartDocument:
			if f, ok := b.file(p.Media); ok {
				cps = append(cps, contentPart{Type: "file", File: f})
			}
		case core.PartToolCall, core.PartToolResult, core.PartReasoning, core.PartSealed:
			b.loss("user."+string(p.Kind), "user messages carry only text, images and documents", core.SeverityDrop)
		}
	}
	if len(cps) == 0 {
		// Every part was dropped: send an empty string, since null content is
		// rejected by servers, and say so.
		b.loss("user.content", "every part of the user message was dropped; it is sent empty", core.SeverityDrop)
		return wireMessage{Role: "user", Content: rawString("")}
	}
	data, err := json.Marshal(cps)
	if err != nil {
		b.fail("user content cannot be encoded: %v", err)
	}
	return wireMessage{Role: "user", Content: data}
}

func (b *builder) imageURL(m *core.Media) (string, bool) {
	switch {
	case m.URL != "":
		return m.URL, true
	case len(m.Data) > 0:
		if m.MIME == "" {
			b.fail("an image with data needs a MIME type")
			return "", false
		}
		return "data:" + m.MIME + ";base64," + base64.StdEncoding.EncodeToString(m.Data), true
	}
	b.loss("image.file_id", "Chat Completions takes images as URLs or data URLs, not file IDs", core.SeverityReject)
	return "", false
}

func (b *builder) file(m *core.Media) (*fileReference, bool) {
	if !b.d.Documents {
		b.loss("document", b.d.name()+" does not accept documents", core.SeverityReject)
		return nil, false
	}
	switch {
	case m.FileID != "":
		return &fileReference{FileID: m.FileID}, true
	case len(m.Data) > 0:
		if m.MIME == "" {
			b.fail("a document with data needs a MIME type")
			return nil, false
		}
		name := m.Title
		if name == "" {
			name = "document"
		}
		return &fileReference{Filename: name, FileData: "data:" + m.MIME + ";base64," + base64.StdEncoding.EncodeToString(m.Data)}, true
	}
	b.loss("document.url", "Chat Completions takes documents as data or file IDs, not URLs", core.SeverityReject)
	return nil, false
}

func (b *builder) tools(req *core.Request, f map[string]any) {
	if len(req.Tools) > 0 {
		tools := make([]json.RawMessage, 0, len(req.Tools))
		for _, t := range req.Tools {
			if t.Kind == core.ToolBuiltin {
				if len(t.Raw) == 0 {
					b.loss("tool."+t.Name, "a builtin tool needs its raw definition", core.SeverityReject)
					continue
				}
				tools = append(tools, t.Raw)
				continue
			}
			var w wireTool
			w.Type = "function"
			w.Function.Name, w.Function.Description = t.Name, t.Description
			w.Function.Parameters, w.Function.Strict = t.Parameters, t.Strict
			data, err := json.Marshal(w)
			if err != nil {
				b.fail("tool %q cannot be encoded: %v", t.Name, err)
				continue
			}
			tools = append(tools, data)
		}
		if len(tools) > 0 {
			f["tools"] = tools
			if req.ParallelToolCalls != nil {
				f["parallel_tool_calls"] = *req.ParallelToolCalls
			}
		}
	}
	if tc := req.ToolChoice; tc != nil {
		switch tc.Mode {
		case core.ToolChoiceAuto, core.ToolChoiceNone, core.ToolChoiceRequired:
			f["tool_choice"] = string(tc.Mode)
		case core.ToolChoiceTool:
			f["tool_choice"] = map[string]any{"type": "function", "function": map[string]any{"name": tc.Name}}
		}
	}
}

func (b *builder) sampling(req *core.Request, f map[string]any) {
	if req.MaxOutputTokens != nil {
		if b.d.LegacyMaxTokens {
			f["max_tokens"] = *req.MaxOutputTokens
		} else {
			f["max_completion_tokens"] = *req.MaxOutputTokens
		}
	}
	if req.Temperature != nil {
		f["temperature"] = *req.Temperature
	}
	if req.TopP != nil {
		f["top_p"] = *req.TopP
	}
	if req.TopK != nil {
		if b.d.TopK {
			f["top_k"] = *req.TopK
		} else {
			b.loss("top_k", b.d.name()+" has no top_k parameter", core.SeverityDrop)
		}
	}
	if len(req.Stop) > 0 {
		f["stop"] = req.Stop
	}
	if req.Seed != nil {
		f["seed"] = *req.Seed
	}
}

func (b *builder) format(req *core.Request, f map[string]any) {
	rf := req.ResponseFormat
	if rf == nil {
		return
	}
	switch rf.Kind {
	case core.FormatText:
	case core.FormatJSONObject:
		f["response_format"] = map[string]any{"type": "json_object"}
	case core.FormatJSONSchema:
		if !b.d.JSONSchema {
			b.loss("response_format.json_schema",
				b.d.name()+" accepts only json_object; with AllowLosses the schema is dropped and json_object is sent",
				core.SeverityReject)
			f["response_format"] = map[string]any{"type": "json_object"}
			return
		}
		name := rf.Name
		if name == "" {
			name = "response"
		}
		js := map[string]any{"name": name, "schema": rf.Schema}
		if rf.Strict {
			js["strict"] = true
		}
		f["response_format"] = map[string]any{"type": "json_schema", "json_schema": js}
	}
}

func (b *builder) hints(req *core.Request, f map[string]any) {
	if req.User != "" {
		f["user"] = req.User
	}
	if req.CacheKey != "" {
		if b.d.PromptCacheKey {
			f["prompt_cache_key"] = req.CacheKey
		} else {
			b.loss("cache_key", b.d.name()+" has no prompt cache key", core.SeverityDrop)
		}
	}
	if req.ServiceTier != "" {
		if b.d.ServiceTier {
			f["service_tier"] = req.ServiceTier
		} else {
			b.loss("service_tier", b.d.name()+" has no service tiers", core.SeverityDrop)
		}
	}
	if len(req.Metadata) > 0 {
		if b.d.Metadata {
			f["metadata"] = req.Metadata
		} else {
			b.loss("metadata", b.d.name()+" accepts no request metadata", core.SeverityDrop)
		}
	}
}

// effortForBudget maps a thinking budget to the nearest effort.
func effortForBudget(tokens int) core.Effort {
	switch {
	case tokens <= 512:
		return core.EffortMinimal
	case tokens <= 4096:
		return core.EffortLow
	case tokens <= 16384:
		return core.EffortMedium
	default:
		return core.EffortHigh
	}
}

func (b *builder) reasoning(rc *core.ReasoningConfig, f map[string]any) {
	if rc == nil {
		return
	}
	if b.d.Reasoning == ReasoningNone {
		b.loss("reasoning", b.d.name()+" has no reasoning setting", core.SeverityDrop)
		return
	}
	if rc.Summary {
		b.loss("reasoning.summary", "Chat Completions cannot request reasoning summaries", core.SeverityDrop)
	}
	if rc.IncludeEncrypted {
		b.loss("reasoning.include_encrypted", "Chat Completions has no encrypted reasoning state", core.SeverityDrop)
	}
	off := rc.Enabled != nil && !*rc.Enabled || rc.Effort == core.EffortNone
	effort := rc.Effort
	if rc.BudgetTokens != nil && !off {
		effort = effortForBudget(*rc.BudgetTokens)
		b.loss("reasoning.budget_tokens", fmt.Sprintf("%d tokens mapped to effort %q", *rc.BudgetTokens, effort), core.SeverityApproximate)
	}
	switch b.d.Reasoning {
	case ReasoningNone:
	case ReasoningOpenAIEffort:
		switch {
		case off:
			f["reasoning_effort"] = string(core.EffortNone)
		case effort != "":
			f["reasoning_effort"] = string(effort)
		case rc.Adaptive:
			b.loss("reasoning.adaptive", "no adaptive mode; the server's default effort applies", core.SeverityDrop)
		}
	case ReasoningDeepSeekThinking:
		b.deepSeekThinking(rc, off, effort, f)
	case ReasoningOpenRouter:
		r := map[string]any{}
		switch {
		case off:
			r["enabled"] = false
		case rc.BudgetTokens != nil:
			r["max_tokens"] = *rc.BudgetTokens
			b.dropLoss("reasoning.budget_tokens")
		case effort != "":
			r["effort"] = string(effort)
		case rc.Enabled != nil:
			r["enabled"] = true
		case rc.Adaptive:
			b.loss("reasoning.adaptive", "no adaptive mode; the router's default applies", core.SeverityDrop)
		}
		if len(r) > 0 {
			f["reasoning"] = r
		}
	}
}

// dropLoss removes an earlier loss by feature, for the case where a later
// look at the dialect shows the setting was carried exactly.
func (b *builder) dropLoss(feature string) {
	kept := b.losses[:0]
	for _, l := range b.losses {
		if l.Feature != feature {
			kept = append(kept, l)
		}
	}
	b.losses = kept
	for k := range b.seen {
		if strings.HasPrefix(k, feature+"|") {
			delete(b.seen, k)
		}
	}
}

func (b *builder) deepSeekThinking(rc *core.ReasoningConfig, off bool, effort core.Effort, f map[string]any) {
	if off {
		f["thinking"] = map[string]any{"type": "disabled"}
		return
	}
	if effort == "" && rc.Enabled == nil {
		if rc.Adaptive {
			b.loss("reasoning.adaptive", "no adaptive mode; the server's default applies", core.SeverityDrop)
		}
		return
	}
	f["thinking"] = map[string]any{"type": "enabled"}
	var sent string
	switch effort {
	case "":
	case core.EffortMinimal, core.EffortLow:
		sent = "low"
	case core.EffortMedium, core.EffortHigh:
		sent = "high"
	case core.EffortXHigh:
		sent = "max"
	case core.EffortNone:
	}
	if sent == "" {
		return
	}
	f["reasoning_effort"] = sent
	if string(effort) != sent {
		b.loss("reasoning.effort", fmt.Sprintf("effort %q sent as %q", effort, sent), core.SeverityApproximate)
	}
}
