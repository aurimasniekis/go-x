package anthropic

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"strconv"
	"time"

	"github.com/aurimasniekis/go-x/llm/core"
)

// Wire types of the request body. Field order is the order of the JSON.

type wireRequest struct {
	Model         string          `json:"model"`
	MaxTokens     int             `json:"max_tokens"`
	System        []any           `json:"system,omitempty"`
	Messages      []wireMessage   `json:"messages"`
	Tools         []any           `json:"tools,omitempty"`
	ToolChoice    *wireToolChoice `json:"tool_choice,omitempty"`
	Temperature   *float64        `json:"temperature,omitempty"`
	TopP          *float64        `json:"top_p,omitempty"`
	TopK          *int            `json:"top_k,omitempty"`
	StopSequences []string        `json:"stop_sequences,omitempty"`
	Thinking      *wireThinking   `json:"thinking,omitempty"`
	OutputConfig  *wireOutput     `json:"output_config,omitempty"`
	Metadata      *wireMetadata   `json:"metadata,omitempty"`
	ServiceTier   string          `json:"service_tier,omitempty"`
	Stream        bool            `json:"stream,omitempty"`
}

type wireMessage struct {
	Role    string `json:"role"`
	Content []any  `json:"content"`
}

type wireCache struct {
	Type string `json:"type"`
	TTL  string `json:"ttl,omitempty"`
}

type textBlock struct {
	Type         string     `json:"type"`
	Text         string     `json:"text"`
	CacheControl *wireCache `json:"cache_control,omitempty"`
}

type wireSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type,omitempty"`
	Data      string `json:"data,omitempty"`
	URL       string `json:"url,omitempty"`
	FileID    string `json:"file_id,omitempty"`
}

type mediaBlock struct {
	Type         string     `json:"type"`
	Source       wireSource `json:"source"`
	Title        string     `json:"title,omitempty"`
	CacheControl *wireCache `json:"cache_control,omitempty"`
}

type toolUseBlock struct {
	Type         string          `json:"type"`
	ID           string          `json:"id"`
	Name         string          `json:"name"`
	Input        json.RawMessage `json:"input"`
	CacheControl *wireCache      `json:"cache_control,omitempty"`
}

type toolResultBlock struct {
	Type         string     `json:"type"`
	ToolUseID    string     `json:"tool_use_id"`
	Content      any        `json:"content,omitempty"`
	IsError      bool       `json:"is_error,omitempty"`
	CacheControl *wireCache `json:"cache_control,omitempty"`
}

type thinkingBlock struct {
	Type      string `json:"type"`
	Thinking  string `json:"thinking"`
	Signature string `json:"signature"`
}

type redactedBlock struct {
	Type string `json:"type"`
	Data string `json:"data"`
}

type wireTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"input_schema"`
	Strict      bool            `json:"strict,omitempty"`
}

type wireToolChoice struct {
	Type                   string `json:"type"`
	Name                   string `json:"name,omitempty"`
	DisableParallelToolUse bool   `json:"disable_parallel_tool_use,omitempty"`
}

type wireThinking struct {
	Type         string `json:"type"`
	BudgetTokens int    `json:"budget_tokens,omitempty"`
	Display      string `json:"display,omitempty"`
}

type wireOutput struct {
	Effort string      `json:"effort,omitempty"`
	Format *wireFormat `json:"format,omitempty"`
}

type wireFormat struct {
	Type   string          `json:"type"`
	Schema json.RawMessage `json:"schema"`
}

type wireMetadata struct {
	UserID string `json:"user_id,omitempty"`
}

// Sealed part types this package writes and reads, in addition to the raw
// block types it passes through under their own names.
const (
	family            = "anthropic"
	sealedSignature   = "signature"
	sealedRedacted    = "redacted_thinking"
	cacheTTLOneHour   = "1h"
	minThinkingBudget = 1024
)

// builder accumulates the losses and cache breakpoints of one request.
type builder struct {
	losses []core.Loss
	caches []**wireCache
	idFix  bool
	ids    map[string]string // original call ID -> wire ID
	used   map[string]string // wire ID -> original call ID
}

func (b *builder) loss(sev core.Severity, feature, format string, args ...any) {
	b.losses = append(b.losses, core.Loss{Feature: feature, Detail: fmt.Sprintf(format, args...), Severity: sev})
}

// cache registers a breakpoint slot for a block and returns the value to
// store in it.
func (b *builder) cache(c *core.CacheControl, slot **wireCache) {
	if c == nil {
		return
	}
	w := &wireCache{Type: "ephemeral"}
	switch {
	case c.TTL <= 0 || c.TTL == 5*time.Minute:
	case c.TTL == time.Hour:
		w.TTL = cacheTTLOneHour
	case c.TTL < 5*time.Minute:
		b.loss(core.SeverityApproximate, "cache.ttl", "TTL %v rounded up to the 5 minute default", c.TTL)
	default:
		w.TTL = cacheTTLOneHour
		b.loss(core.SeverityApproximate, "cache.ttl", "TTL %v rounded to 1 hour", c.TTL)
	}
	*slot = w
	b.caches = append(b.caches, slot)
}

// normalizeCaches enforces the API's rules: at most four breakpoints (the
// earliest extras are dropped) and no 1 hour breakpoint after a 5 minute
// one (it is lowered to 5 minutes).
func (b *builder) normalizeCaches() {
	if extra := len(b.caches) - 4; extra > 0 {
		for _, s := range b.caches[:extra] {
			*s = nil
		}
		b.loss(core.SeverityDrop, "cache_control", "%d cache breakpoints dropped: the API allows at most 4", extra)
		b.caches = b.caches[extra:]
	}
	short := false
	lowered := false
	for _, s := range b.caches {
		w := *s
		if w.TTL == cacheTTLOneHour && short {
			w.TTL = ""
			lowered = true
		}
		if w.TTL == "" {
			short = true
		}
	}
	if lowered {
		b.loss(core.SeverityApproximate, "cache.ttl", "a 1 hour breakpoint after a 5 minute one was lowered to 5 minutes: the API requires non-increasing TTLs")
	}
}

// toolID makes a call ID acceptable to the API (letters, digits, '_' and
// '-'); the same mapping is applied to calls and results so they still
// match.
func (b *builder) toolID(id string) string {
	if w, ok := b.ids[id]; ok {
		return w
	}
	w := b.cleanID(id)
	// Two different original IDs must not share a wire ID, or a result could
	// match the wrong call: add a numeric suffix until it is unique.
	for n := 2; ; n++ {
		if orig, taken := b.used[w]; !taken || orig == id {
			break
		}
		w = b.cleanID(id) + "_" + strconv.Itoa(n)
		b.idFix = true
	}
	if b.ids == nil {
		b.ids, b.used = map[string]string{}, map[string]string{}
	}
	b.ids[id], b.used[w] = w, id
	return w
}

func (b *builder) cleanID(id string) string {
	ok := true
	for i := range len(id) {
		if !idByte(id[i]) {
			ok = false
			break
		}
	}
	if ok && id != "" {
		return id
	}
	b.idFix = true
	if id == "" {
		return "call_empty"
	}
	out := []byte(id)
	for i, c := range out {
		if !idByte(c) {
			out[i] = '_'
		}
	}
	return string(out)
}

func idByte(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-'
}

func invalid(format string, args ...any) error {
	return &core.Error{Kind: core.ErrorKindInvalidRequest, Message: fmt.Sprintf(format, args...)}
}

// media converts an image or document part.
func (b *builder) media(p core.Part) (any, bool) {
	m := p.Media
	var src wireSource
	switch {
	case len(m.Data) > 0 && p.Kind == core.PartDocument && m.MIME == "text/plain":
		src = wireSource{Type: "text", MediaType: "text/plain", Data: string(m.Data)}
	case len(m.Data) > 0:
		src = wireSource{Type: "base64", MediaType: m.MIME, Data: base64.StdEncoding.EncodeToString(m.Data)}
	case m.URL != "":
		src = wireSource{Type: "url", URL: m.URL}
	case m.FileID != "":
		src = wireSource{Type: "file", FileID: m.FileID}
	default:
		b.loss(core.SeverityDrop, string(p.Kind), "media with no data, URL or file ID was dropped")
		return nil, false
	}
	if src.Type == "base64" && m.MIME == "" {
		b.loss(core.SeverityDrop, string(p.Kind), "media with data but no MIME type was dropped")
		return nil, false
	}
	blk := &mediaBlock{Type: string(p.Kind), Source: src}
	if p.Kind == core.PartDocument {
		blk.Title = m.Title
	}
	b.cache(p.Cache, &blk.CacheControl)
	return blk, true
}

func (b *builder) textPart(p core.Part) (any, bool) {
	if p.Text == "" {
		return nil, false
	}
	blk := &textBlock{Type: "text", Text: p.Text}
	b.cache(p.Cache, &blk.CacheControl)
	return blk, true
}

func (b *builder) toolResult(p core.Part) any {
	tr := p.ToolResult
	blk := &toolResultBlock{Type: "tool_result", ToolUseID: b.toolID(tr.CallID), IsError: tr.IsError}
	var content []any
	for _, q := range tr.Content {
		switch q.Kind {
		case core.PartText:
			if x, ok := b.textPart(q); ok {
				content = append(content, x)
			}
		case core.PartImage:
			if x, ok := b.media(q); ok {
				content = append(content, x)
			}
		case core.PartDocument, core.PartToolCall, core.PartToolResult, core.PartReasoning, core.PartSealed, core.PartRefusal:
			b.loss(core.SeverityDrop, "tool_result.content", "a %s part inside a tool result was dropped", q.Kind)
		}
	}
	if len(content) == 1 {
		if t, ok := content[0].(*textBlock); ok && t.CacheControl == nil {
			blk.Content = t.Text
		} else {
			blk.Content = content
		}
	} else if len(content) > 1 {
		blk.Content = content
	}
	b.cache(p.Cache, &blk.CacheControl)
	return blk
}

func (b *builder) toolCall(p core.Part) any {
	tc := p.ToolCall
	input := tc.Arguments
	if len(input) == 0 {
		input = json.RawMessage("{}")
	} else if !json.Valid(input) {
		b.loss(core.SeverityApproximate, "tool_call.arguments", "arguments of call %q are not valid JSON and were sent as {}", tc.Name)
		input = json.RawMessage("{}")
	}
	blk := &toolUseBlock{Type: "tool_use", ID: b.toolID(tc.ID), Name: tc.Name, Input: input}
	b.cache(p.Cache, &blk.CacheControl)
	return blk
}

// userBlocks converts the parts of a user or tool message. Tool results
// come first, as the API requires.
func (b *builder) userBlocks(parts []core.Part) []any {
	var results, rest []any
	for _, p := range parts {
		switch p.Kind {
		case core.PartText, core.PartRefusal:
			if x, ok := b.textPart(p); ok {
				rest = append(rest, x)
			}
		case core.PartImage, core.PartDocument:
			if x, ok := b.media(p); ok {
				rest = append(rest, x)
			}
		case core.PartToolResult:
			results = append(results, b.toolResult(p))
		case core.PartToolCall, core.PartReasoning, core.PartSealed:
			b.loss(core.SeverityDrop, "message.parts", "a %s part in a user message was dropped", p.Kind)
		}
	}
	return append(results, rest...)
}

// assistantBlocks converts the parts of an assistant message.
func (b *builder) assistantBlocks(parts []core.Part) []any {
	var out []any
	for i := 0; i < len(parts); i++ {
		p := parts[i]
		switch p.Kind {
		case core.PartText, core.PartRefusal:
			if x, ok := b.textPart(p); ok {
				out = append(out, x)
			}
		case core.PartToolCall:
			out = append(out, b.toolCall(p))
		case core.PartReasoning:
			if i+1 < len(parts) && isSignature(parts[i+1]) {
				out = append(out, &thinkingBlock{Type: "thinking", Thinking: p.Reasoning.Text, Signature: parts[i+1].Sealed.Data})
				i++
				continue
			}
			b.loss(core.SeverityDrop, "reasoning", "reasoning without an Anthropic signature cannot be replayed and was dropped")
		case core.PartSealed:
			if x, ok := b.sealed(p); ok {
				out = append(out, x)
			}
		case core.PartImage, core.PartDocument, core.PartToolResult:
			b.loss(core.SeverityDrop, "message.parts", "a %s part in an assistant message was dropped", p.Kind)
		}
		if p.Cache != nil && (p.Kind == core.PartReasoning || p.Kind == core.PartSealed) {
			b.loss(core.SeverityDrop, "cache_control", "a cache breakpoint on a %s part was dropped", p.Kind)
		}
	}
	return out
}

func isSignature(p core.Part) bool {
	return p.Kind == core.PartSealed && p.Sealed != nil && p.Sealed.Family == family && p.Sealed.Type == sealedSignature
}

func (b *builder) sealed(p core.Part) (any, bool) {
	s := p.Sealed
	switch {
	case s.Family != family:
		b.loss(core.SeverityDrop, "sealed", "sealed state of family %q cannot be replayed to Anthropic and was dropped", s.Family)
	case s.Type == sealedSignature:
		b.loss(core.SeverityDrop, "sealed", "a thinking signature without its reasoning part was dropped")
	case s.Type == sealedRedacted:
		return &redactedBlock{Type: "redacted_thinking", Data: s.Data}, true
	case json.Valid([]byte(s.Data)):
		return json.RawMessage(s.Data), true
	default:
		b.loss(core.SeverityDrop, "sealed", "sealed block %q is not valid JSON and was dropped", s.Type)
	}
	return nil, false
}

// systemBlocks converts system parts; only text can be carried.
func (b *builder) systemBlocks(parts []core.Part) []any {
	var out []any
	for _, p := range parts {
		if p.Kind != core.PartText && p.Kind != core.PartRefusal {
			b.loss(core.SeverityDrop, "system", "a %s part in the system prompt was dropped: only text is supported", p.Kind)
			continue
		}
		if x, ok := b.textPart(p); ok {
			out = append(out, x)
		}
	}
	return out
}

// effortFor maps a neutral effort to the API's effort levels.
func effortFor(e core.Effort) string {
	switch e {
	case core.EffortMinimal, core.EffortLow:
		return "low"
	case core.EffortMedium, core.EffortHigh, core.EffortXHigh:
		return string(e)
	case core.EffortNone:
		return ""
	}
	return ""
}

// reasoning translates ReasoningConfig into the thinking and effort
// settings. It reports whether thinking is on (adaptive or budgeted), which
// forbids temperature and top_k.
func (b *builder) reasoning(rc *core.ReasoningConfig, maxTokens int, w *wireRequest) (thinking bool) {
	if rc == nil {
		return false
	}
	display := ""
	if rc.Summary {
		display = "summarized"
	}
	switch {
	case rc.Enabled != nil && !*rc.Enabled, rc.Effort == core.EffortNone && rc.BudgetTokens == nil:
		w.Thinking = &wireThinking{Type: "disabled"}
		return false
	case rc.BudgetTokens != nil:
		budget := *rc.BudgetTokens
		if budget < minThinkingBudget {
			b.loss(core.SeverityApproximate, "reasoning.budget_tokens", "budget %d raised to the minimum of %d", budget, minThinkingBudget)
			budget = minThinkingBudget
		}
		if budget >= maxTokens {
			budget = maxTokens - 1
			b.loss(core.SeverityApproximate, "reasoning.budget_tokens", "budget lowered to %d, below max_tokens", budget)
		}
		if budget < minThinkingBudget {
			b.loss(core.SeverityDrop, "reasoning", "max_tokens %d leaves no room for the minimum thinking budget; thinking was not enabled", maxTokens)
			return false
		}
		w.Thinking = &wireThinking{Type: "enabled", BudgetTokens: budget, Display: display}
	default:
		w.Thinking = &wireThinking{Type: "adaptive", Display: display}
	}
	if eff := effortFor(rc.Effort); eff != "" {
		w.OutputConfig = &wireOutput{Effort: eff}
	}
	return true
}

// build translates req into a request body. stream selects the "stream"
// flag. It returns the JSON body and the losses found.
func (c *Client) build(req *core.Request, stream bool) ([]byte, []core.Loss, error) {
	b := &builder{}
	maxTokens := c.maxTokens
	if req.MaxOutputTokens != nil {
		if *req.MaxOutputTokens <= 0 {
			return nil, nil, invalid("max output tokens must be positive")
		}
		maxTokens = *req.MaxOutputTokens
	}
	w := &wireRequest{Model: req.Model, MaxTokens: maxTokens, Stream: stream}

	system := req.System
	var msgs []wireMessage
	sawNonSystem := false
	add := func(role string, blocks []any) {
		if len(blocks) == 0 {
			return
		}
		if n := len(msgs); n > 0 && msgs[n-1].Role == role {
			msgs[n-1].Content = append(msgs[n-1].Content, blocks...)
			return
		}
		msgs = append(msgs, wireMessage{Role: role, Content: blocks})
	}
	// System parts first, so cache breakpoints are numbered in the order
	// the API processes them (system, then messages).
	var hoisted []core.Part
	for _, m := range req.Messages {
		switch m.Role {
		case core.RoleSystem, core.RoleDeveloper:
			if sawNonSystem {
				b.loss(core.SeverityApproximate, "message.system", "a %s message after the conversation started was moved to the system prompt", m.Role)
			}
			hoisted = append(hoisted, m.Parts...)
		case core.RoleUser, core.RoleTool, core.RoleAssistant:
			sawNonSystem = true
		}
	}
	w.System = b.systemBlocks(append(append([]core.Part(nil), system...), hoisted...))
	for _, m := range req.Messages {
		switch m.Role {
		case core.RoleSystem, core.RoleDeveloper:
		case core.RoleUser, core.RoleTool:
			add("user", b.userBlocks(m.Parts))
		case core.RoleAssistant:
			add("assistant", b.assistantBlocks(m.Parts))
		default:
			return nil, nil, invalid("unknown message role %q", m.Role)
		}
	}
	if len(msgs) == 0 {
		return nil, nil, invalid("no message with content")
	}
	if msgs[0].Role != "user" {
		b.loss(core.SeverityApproximate, "messages", "the conversation starts with an assistant message; the API may reject it")
	}
	w.Messages = msgs

	for _, t := range req.Tools {
		switch t.Kind {
		case core.ToolBuiltin:
			if len(t.Raw) == 0 || !json.Valid(t.Raw) {
				return nil, nil, invalid("builtin tool %q needs a valid JSON Raw definition", t.Name)
			}
			w.Tools = append(w.Tools, t.Raw)
		case core.ToolFunction, "":
			schema := t.Parameters
			if len(schema) == 0 {
				schema = json.RawMessage(`{"type":"object"}`)
			}
			w.Tools = append(w.Tools, wireTool{Name: t.Name, Description: t.Description, InputSchema: schema, Strict: t.Strict})
		default:
			return nil, nil, invalid("tool %q has unknown kind %q", t.Name, t.Kind)
		}
	}
	if tc := req.ToolChoice; tc != nil {
		switch tc.Mode {
		case core.ToolChoiceAuto:
			w.ToolChoice = &wireToolChoice{Type: "auto"}
		case core.ToolChoiceNone:
			w.ToolChoice = &wireToolChoice{Type: "none"}
		case core.ToolChoiceRequired:
			w.ToolChoice = &wireToolChoice{Type: "any"}
		case core.ToolChoiceTool:
			w.ToolChoice = &wireToolChoice{Type: "tool", Name: tc.Name}
		default:
			return nil, nil, invalid("unknown tool choice mode %q", tc.Mode)
		}
	}
	if req.ParallelToolCalls != nil && !*req.ParallelToolCalls && len(w.Tools) > 0 {
		if w.ToolChoice == nil {
			w.ToolChoice = &wireToolChoice{Type: "auto"}
		}
		if w.ToolChoice.Type != "none" {
			w.ToolChoice.DisableParallelToolUse = true
		}
	}

	w.Temperature, w.TopP, w.TopK, w.StopSequences = req.Temperature, req.TopP, req.TopK, req.Stop
	if b.reasoning(req.Reasoning, maxTokens, w) {
		if w.Temperature != nil {
			w.Temperature = nil
			b.loss(core.SeverityDrop, "temperature", "temperature is not allowed with thinking and was dropped")
		}
		if w.TopK != nil {
			w.TopK = nil
			b.loss(core.SeverityDrop, "top_k", "top_k is not allowed with thinking and was dropped")
		}
	}
	if req.Seed != nil {
		b.loss(core.SeverityDrop, "seed", "the Messages API has no seed")
	}

	if f := req.ResponseFormat; f != nil {
		switch f.Kind {
		case core.FormatText, "":
		case core.FormatJSONSchema:
			if len(f.Schema) == 0 || !json.Valid(f.Schema) {
				return nil, nil, invalid("response format json_schema needs a valid Schema")
			}
			if w.OutputConfig == nil {
				w.OutputConfig = &wireOutput{}
			}
			w.OutputConfig.Format = &wireFormat{Type: "json_schema", Schema: f.Schema}
		case core.FormatJSONObject:
			b.loss(core.SeverityReject, "response_format.json_object", "the Messages API has no generic JSON mode; use a json_schema response format")
		default:
			return nil, nil, invalid("unknown response format %q", f.Kind)
		}
	}

	user := req.User
	if user == "" {
		user = req.Metadata["user_id"]
	}
	if user != "" {
		w.Metadata = &wireMetadata{UserID: user}
	}
	for k := range req.Metadata {
		if k != "user_id" {
			b.loss(core.SeverityDrop, "metadata", "metadata key %q was dropped: the API accepts only user_id", k)
			break
		}
	}
	w.ServiceTier = req.ServiceTier

	b.normalizeCaches()
	if b.idFix {
		b.loss(core.SeverityApproximate, "tool_call.id", "tool call IDs were rewritten to letters, digits, '_' and '-'")
	}

	body, err := json.Marshal(w)
	if err != nil {
		return nil, nil, fmt.Errorf("anthropic: encoding request: %w", err)
	}
	if len(req.Extra) > 0 {
		var m map[string]json.RawMessage
		if err := json.Unmarshal(body, &m); err != nil {
			return nil, nil, fmt.Errorf("anthropic: merging extra fields: %w", err)
		}
		maps.Copy(m, req.Extra)
		if stream {
			m["stream"] = json.RawMessage("true")
		} else {
			delete(m, "stream")
		}
		if body, err = json.Marshal(m); err != nil {
			return nil, nil, fmt.Errorf("anthropic: encoding request: %w", err)
		}
	}
	return body, b.losses, nil
}

// prepare validates req and builds its body, applying the loss policy.
func (c *Client) prepare(ctx context.Context, req *core.Request, stream bool) ([]byte, []core.Loss, error) {
	if err := c.ready(ctx); err != nil {
		return nil, nil, err
	}
	if err := req.Validate(); err != nil {
		return nil, nil, c.stamp(err)
	}
	body, losses, err := c.build(req, stream)
	if err != nil {
		return nil, nil, c.stamp(err)
	}
	if err := core.CheckLosses(losses, req.AllowLosses); err != nil {
		return nil, nil, err
	}
	return body, losses, nil
}

// stamp sets the provider name on a core error built without it.
func (c *Client) stamp(err error) error {
	var ce *core.Error
	if errors.As(err, &ce) && ce.Provider == "" {
		ce.Provider = c.name
	}
	return err
}
