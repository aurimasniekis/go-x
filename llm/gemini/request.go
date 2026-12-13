package gemini

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"maps"
	"strconv"
	"strings"

	"github.com/aurimasniekis/go-x/llm/core"
)

// Wire types of the generateContent request and response. They are shared
// between both directions; omitempty keeps requests minimal.

type wirePart struct {
	Text             *string               `json:"text,omitempty"`
	Thought          bool                  `json:"thought,omitempty"`
	ThoughtSignature string                `json:"thoughtSignature,omitempty"`
	InlineData       *wireBlob             `json:"inlineData,omitempty"`
	FileData         *wireFileData         `json:"fileData,omitempty"`
	FunctionCall     *wireFunctionCall     `json:"functionCall,omitempty"`
	FunctionResponse *wireFunctionResponse `json:"functionResponse,omitempty"`
}

type wireBlob struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

type wireFileData struct {
	MimeType string `json:"mimeType,omitempty"`
	FileURI  string `json:"fileUri"`
}

type wireFunctionCall struct {
	ID   string          `json:"id,omitempty"`
	Name string          `json:"name"`
	Args json.RawMessage `json:"args,omitempty"`
}

type wireFunctionResponse struct {
	ID       string          `json:"id,omitempty"`
	Name     string          `json:"name"`
	Response json.RawMessage `json:"response"`
}

type wireContent struct {
	Role  string     `json:"role,omitempty"`
	Parts []wirePart `json:"parts"`
}

type wireDeclaration struct {
	Name                 string          `json:"name"`
	Description          string          `json:"description,omitempty"`
	ParametersJSONSchema json.RawMessage `json:"parametersJsonSchema,omitempty"`
}

type wireToolConfig struct {
	FunctionCallingConfig struct {
		Mode                 string   `json:"mode"`
		AllowedFunctionNames []string `json:"allowedFunctionNames,omitempty"`
	} `json:"functionCallingConfig"`
}

type wireThinking struct {
	ThinkingBudget  *int `json:"thinkingBudget,omitempty"`
	IncludeThoughts bool `json:"includeThoughts,omitempty"`
}

type wireGeneration struct {
	MaxOutputTokens    *int            `json:"maxOutputTokens,omitempty"`
	Temperature        *float64        `json:"temperature,omitempty"`
	TopP               *float64        `json:"topP,omitempty"`
	TopK               *int            `json:"topK,omitempty"`
	StopSequences      []string        `json:"stopSequences,omitempty"`
	Seed               *int64          `json:"seed,omitempty"`
	ResponseMimeType   string          `json:"responseMimeType,omitempty"`
	ResponseJSONSchema json.RawMessage `json:"responseJsonSchema,omitempty"`
	ThinkingConfig     *wireThinking   `json:"thinkingConfig,omitempty"`
}

func (g *wireGeneration) empty() bool {
	return g.MaxOutputTokens == nil && g.Temperature == nil && g.TopP == nil && g.TopK == nil &&
		len(g.StopSequences) == 0 && g.Seed == nil && g.ResponseMimeType == "" &&
		len(g.ResponseJSONSchema) == 0 && g.ThinkingConfig == nil
}

type wireRequest struct {
	SystemInstruction *wireContent      `json:"systemInstruction,omitempty"`
	Contents          []wireContent     `json:"contents"`
	Tools             []json.RawMessage `json:"tools,omitempty"`
	ToolConfig        *wireToolConfig   `json:"toolConfig,omitempty"`
	GenerationConfig  *wireGeneration   `json:"generationConfig,omitempty"`
}

type builder struct {
	req    *core.Request
	losses []core.Loss
	seen   map[string]bool
}

// loss records a loss once per feature and severity.
func (b *builder) loss(feature, detail string, sev core.Severity) {
	key := feature + "/" + string(sev)
	if b.seen[key] {
		return
	}
	if b.seen == nil {
		b.seen = map[string]bool{}
	}
	b.seen[key] = true
	b.losses = append(b.losses, core.Loss{Feature: feature, Detail: detail, Severity: sev})
}

func invalid(format string, args ...any) error {
	return &core.Error{Kind: core.ErrorKindInvalidRequest, Provider: providerName, Message: fmt.Sprintf(format, args...)}
}

// buildRequest translates req into a generateContent body and the losses
// the translation causes.
func buildRequest(req *core.Request) ([]byte, []core.Loss, error) {
	b := &builder{req: req}
	var w wireRequest

	var system []wirePart
	for _, p := range req.System {
		system = append(system, b.systemParts(p)...)
	}
	for i, m := range req.Messages {
		var role string
		switch m.Role {
		case core.RoleSystem, core.RoleDeveloper:
			b.loss("messages.system_role", "system and developer messages inside the conversation were moved into systemInstruction", core.SeverityApproximate)
			for _, p := range m.Parts {
				system = append(system, b.systemParts(p)...)
			}
			continue
		case core.RoleUser, core.RoleTool:
			role = "user"
		case core.RoleAssistant:
			role = "model"
		default:
			return nil, nil, invalid("message %d has unsupported role %q", i, m.Role)
		}
		parts, err := b.convertParts(i, m.Parts)
		if err != nil {
			return nil, nil, err
		}
		if len(parts) == 0 {
			continue
		}
		if n := len(w.Contents); n > 0 && w.Contents[n-1].Role == role {
			w.Contents[n-1].Parts = append(w.Contents[n-1].Parts, parts...)
		} else {
			w.Contents = append(w.Contents, wireContent{Role: role, Parts: parts})
		}
	}
	if len(w.Contents) == 0 {
		return nil, nil, invalid("the conversation has no content besides system messages")
	}
	if len(system) > 0 {
		w.SystemInstruction = &wireContent{Parts: system}
	}

	hasFunctions, err := b.tools(&w)
	if err != nil {
		return nil, nil, err
	}
	b.toolChoice(&w, hasFunctions)
	if err := b.generation(&w); err != nil {
		return nil, nil, err
	}
	b.hints()

	body, err := marshalWithExtra(&w, req.Extra)
	if err != nil {
		return nil, nil, err
	}
	return body, b.losses, nil
}

func marshalWithExtra(w *wireRequest, extra map[string]json.RawMessage) ([]byte, error) {
	body, err := json.Marshal(w)
	if err != nil {
		return nil, invalid("encoding the request failed: %v", err)
	}
	if len(extra) == 0 {
		return body, nil
	}
	m := map[string]json.RawMessage{}
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, invalid("encoding the request failed: %v", err)
	}
	maps.Copy(m, extra)
	body, err = json.Marshal(m)
	if err != nil {
		return nil, invalid("Extra holds invalid JSON: %v", err)
	}
	return body, nil
}

func textPart(s string) wirePart { return wirePart{Text: &s} }

func (b *builder) systemParts(p core.Part) []wirePart {
	switch p.Kind {
	case core.PartText, core.PartRefusal:
		return []wirePart{textPart(p.Text)}
	case core.PartImage, core.PartDocument, core.PartToolCall, core.PartToolResult, core.PartReasoning, core.PartSealed:
		b.loss("system."+string(p.Kind), "systemInstruction carries text only; the part was dropped", core.SeverityDrop)
	}
	return nil
}

func (b *builder) convertParts(msg int, parts []core.Part) ([]wirePart, error) {
	var out []wirePart
	for _, p := range parts {
		switch p.Kind {
		case core.PartText, core.PartRefusal:
			out = append(out, textPart(p.Text))
		case core.PartImage, core.PartDocument:
			wp, err := mediaPart(p.Media)
			if err != nil {
				return nil, err
			}
			out = append(out, wp)
		case core.PartToolCall:
			args := p.ToolCall.Arguments
			if len(args) == 0 {
				args = json.RawMessage("{}")
			}
			if !json.Valid(args) {
				return nil, invalid("arguments of tool call %q are not valid JSON", p.ToolCall.Name)
			}
			fc := &wireFunctionCall{Name: p.ToolCall.Name, Args: args}
			if !strings.HasPrefix(p.ToolCall.ID, syntheticIDPrefix) {
				fc.ID = p.ToolCall.ID
			}
			out = append(out, wirePart{FunctionCall: fc})
		case core.PartToolResult:
			wp, err := b.toolResult(msg, p.ToolResult)
			if err != nil {
				return nil, err
			}
			out = append(out, wp)
		case core.PartReasoning:
			// Thought summaries are not needed to continue a conversation;
			// the thought signatures (sealed parts) carry the state.
		case core.PartSealed:
			if p.Sealed.Family != Family || p.Sealed.Type != SealedThoughtSignature {
				b.loss("sealed."+p.Sealed.Family, "sealed state of another provider family was dropped", core.SeverityDrop)
				continue
			}
			if n := len(out); n > 0 && out[n-1].ThoughtSignature == "" && out[n-1].FunctionResponse == nil {
				out[n-1].ThoughtSignature = p.Sealed.Data
			} else {
				wp := textPart("")
				wp.ThoughtSignature = p.Sealed.Data
				out = append(out, wp)
			}
		}
	}
	return out, nil
}

func mediaPart(m *core.Media) (wirePart, error) {
	switch {
	case len(m.Data) > 0:
		if m.MIME == "" {
			return wirePart{}, invalid("media with inline data needs a MIME type")
		}
		return wirePart{InlineData: &wireBlob{MimeType: m.MIME, Data: base64.StdEncoding.EncodeToString(m.Data)}}, nil
	case m.URL != "":
		return wirePart{FileData: &wireFileData{MimeType: m.MIME, FileURI: m.URL}}, nil
	case m.FileID != "":
		return wirePart{FileData: &wireFileData{MimeType: m.MIME, FileURI: m.FileID}}, nil
	}
	return wirePart{}, invalid("media has no data, URL or file ID")
}

// toolResult builds a functionResponse. Gemini wants the function name, which
// a core.ToolResult lacks, so it is looked up from the call it answers.
func (b *builder) toolResult(msg int, tr *core.ToolResult) (wirePart, error) {
	name, id, ok := b.callFor(msg, tr.CallID)
	if !ok {
		return wirePart{}, invalid("tool result answers call %q, which is not in the earlier messages", tr.CallID)
	}
	var texts []string
	for _, c := range tr.Content {
		switch c.Kind {
		case core.PartText, core.PartRefusal:
			texts = append(texts, c.Text)
		case core.PartImage, core.PartDocument, core.PartToolCall, core.PartToolResult, core.PartReasoning, core.PartSealed:
			b.loss("tool_result."+string(c.Kind), "tool results carry text only; the part was dropped", core.SeverityDrop)
		}
	}
	text := strings.Join(texts, "\n")
	var resp []byte
	var obj map[string]json.RawMessage
	switch {
	case !tr.IsError && json.Unmarshal([]byte(text), &obj) == nil && obj != nil:
		resp = []byte(text)
	case tr.IsError:
		resp, _ = json.Marshal(map[string]string{"error": text}) //nolint:errchkjson // a string map always marshals
	default:
		resp, _ = json.Marshal(map[string]string{"output": text}) //nolint:errchkjson // a string map always marshals
	}
	return wirePart{FunctionResponse: &wireFunctionResponse{ID: id, Name: name, Response: resp}}, nil
}

// callFor finds the tool call a result answers, searching the messages
// before msg from the nearest backwards. id is empty for a synthetic call ID.
func (b *builder) callFor(msg int, callID string) (name, id string, ok bool) {
	for i := msg - 1; i >= 0; i-- {
		for _, p := range b.req.Messages[i].Parts {
			if p.Kind == core.PartToolCall && p.ToolCall != nil && p.ToolCall.ID == callID {
				if strings.HasPrefix(callID, syntheticIDPrefix) {
					return p.ToolCall.Name, "", true
				}
				return p.ToolCall.Name, callID, true
			}
		}
	}
	return "", "", false
}

func (b *builder) tools(w *wireRequest) (hasFunctions bool, err error) {
	var decls []wireDeclaration
	var builtin []json.RawMessage
	for _, t := range b.req.Tools {
		switch t.Kind {
		case core.ToolFunction, "":
			d := wireDeclaration{Name: t.Name, Description: t.Description}
			if len(t.Parameters) > 0 {
				if !json.Valid(t.Parameters) {
					return false, invalid("parameters of tool %q are not valid JSON", t.Name)
				}
				d.ParametersJSONSchema = t.Parameters
			}
			if t.Strict {
				b.loss("tool.strict", "Gemini cannot enforce function schemas strictly", core.SeverityApproximate)
			}
			decls = append(decls, d)
		case core.ToolBuiltin:
			if len(t.Raw) == 0 {
				b.loss("tool.builtin", "built-in tool "+t.Name+" has no Raw definition", core.SeverityReject)
				continue
			}
			if !json.Valid(t.Raw) {
				return false, invalid("raw definition of tool %q is not valid JSON", t.Name)
			}
			builtin = append(builtin, t.Raw)
		default:
			return false, invalid("tool %q has unknown kind %q", t.Name, t.Kind)
		}
	}
	if len(decls) > 0 {
		raw, merr := json.Marshal(map[string][]wireDeclaration{"functionDeclarations": decls})
		if merr != nil {
			return false, invalid("encoding tools failed: %v", merr)
		}
		w.Tools = append(w.Tools, raw)
	}
	w.Tools = append(w.Tools, builtin...)
	return len(decls) > 0, nil
}

func (b *builder) toolChoice(w *wireRequest, hasFunctions bool) {
	if pc := b.req.ParallelToolCalls; pc != nil && !*pc {
		b.loss("parallel_tool_calls", "Gemini cannot forbid several tool calls in one turn", core.SeverityApproximate)
	}
	tc := b.req.ToolChoice
	if tc == nil || tc.Mode == core.ToolChoiceAuto && !hasFunctions {
		return
	}
	if !hasFunctions {
		if tc.Mode != core.ToolChoiceNone {
			b.loss("tool_choice", "tool choice without function tools was dropped", core.SeverityDrop)
		}
		return
	}
	cfg := &wireToolConfig{}
	switch tc.Mode {
	case core.ToolChoiceNone:
		cfg.FunctionCallingConfig.Mode = "NONE"
	case core.ToolChoiceRequired:
		cfg.FunctionCallingConfig.Mode = "ANY"
	case core.ToolChoiceTool:
		cfg.FunctionCallingConfig.Mode = "ANY"
		cfg.FunctionCallingConfig.AllowedFunctionNames = []string{tc.Name}
	case core.ToolChoiceAuto:
		cfg.FunctionCallingConfig.Mode = "AUTO"
	default:
		b.loss("tool_choice", "unknown tool choice mode "+string(tc.Mode)+" was dropped", core.SeverityDrop)
		return
	}
	w.ToolConfig = cfg
}

func (b *builder) generation(w *wireRequest) error {
	r := b.req
	g := &wireGeneration{
		MaxOutputTokens: r.MaxOutputTokens, Temperature: r.Temperature, TopP: r.TopP, TopK: r.TopK,
		StopSequences: r.Stop, Seed: r.Seed,
	}
	if f := r.ResponseFormat; f != nil {
		switch f.Kind {
		case core.FormatText, "":
		case core.FormatJSONObject:
			g.ResponseMimeType = "application/json"
		case core.FormatJSONSchema:
			if len(f.Schema) == 0 || !json.Valid(f.Schema) {
				return invalid("response format json_schema needs a valid Schema")
			}
			g.ResponseMimeType = "application/json"
			g.ResponseJSONSchema = f.Schema
		default:
			return invalid("unknown response format kind %q", f.Kind)
		}
	}
	if r.Reasoning != nil {
		g.ThinkingConfig = b.thinking(r.Reasoning)
	}
	if !g.empty() {
		w.GenerationConfig = g
	}
	return nil
}

// thinkingBudget maps an effort to a thinkingBudget in tokens.
func thinkingBudget(e core.Effort) (int, bool) {
	switch e {
	case core.EffortNone:
		return 0, true
	case core.EffortMinimal:
		return 512, true
	case core.EffortLow:
		return 2048, true
	case core.EffortMedium:
		return 8192, true
	case core.EffortHigh:
		return 16384, true
	case core.EffortXHigh:
		return 32768, true
	}
	return 0, false
}

func (b *builder) thinking(r *core.ReasoningConfig) *wireThinking {
	t := &wireThinking{IncludeThoughts: r.Summary}
	switch {
	case r.Enabled != nil && !*r.Enabled:
		t.ThinkingBudget, t.IncludeThoughts = new(int), false
	case r.BudgetTokens != nil:
		t.ThinkingBudget = new(*r.BudgetTokens)
	case r.Adaptive:
		t.ThinkingBudget = new(-1)
	case r.Effort != "":
		n, ok := thinkingBudget(r.Effort)
		if !ok {
			b.loss("reasoning.effort", "unknown effort "+string(r.Effort)+" was dropped", core.SeverityDrop)
			break
		}
		t.ThinkingBudget = &n
		if r.Effort != core.EffortNone {
			b.loss("reasoning.effort", "the effort was translated to a thinkingBudget of "+strconv.Itoa(n)+" tokens", core.SeverityApproximate)
		}
	}
	if t.ThinkingBudget == nil && !t.IncludeThoughts {
		return nil
	}
	return t
}

// hints records the request hints Gemini has no field for.
func (b *builder) hints() {
	r := b.req
	if r.CacheKey != "" {
		b.loss("cache_key", "Gemini has no cache key; use Request.Extra[\"cachedContent\"] with a cached content resource", core.SeverityDrop)
	}
	if r.ServiceTier != "" {
		b.loss("service_tier", "the service tier was dropped", core.SeverityDrop)
	}
	if r.User != "" {
		b.loss("user", "Gemini has no end-user field", core.SeverityDrop)
	}
	if len(r.Metadata) > 0 {
		b.loss("metadata", "Gemini has no request metadata", core.SeverityDrop)
	}
}
