package core

import (
	"encoding/json"
	"fmt"
	"time"
)

// Role is the author of a [Message].
type Role string

// The roles a [Message] can have.
const (
	// RoleSystem carries instructions from the application. Most
	// requests put these in [Request.System] instead.
	RoleSystem Role = "system"
	// RoleDeveloper is like [RoleSystem] for providers that distinguish
	// the two (OpenAI reasoning models).
	RoleDeveloper Role = "developer"
	// RoleUser carries input from the end user.
	RoleUser Role = "user"
	// RoleAssistant carries model output replayed as history.
	RoleAssistant Role = "assistant"
	// RoleTool carries [PartToolResult] parts answering tool calls.
	RoleTool Role = "tool"
)

// PartKind tags what a [Part] holds. Only the field matching the kind is
// meaningful.
type PartKind string

// The kinds of [Part].
const (
	// PartText is plain text in [Part.Text].
	PartText PartKind = "text"
	// PartImage is an image in [Part.Media].
	PartImage PartKind = "image"
	// PartDocument is a document such as a PDF in [Part.Media].
	PartDocument PartKind = "document"
	// PartToolCall is a request from the model to run a tool, in
	// [Part.ToolCall].
	PartToolCall PartKind = "tool_call"
	// PartToolResult is the answer to a tool call, in [Part.ToolResult].
	PartToolResult PartKind = "tool_result"
	// PartReasoning is visible reasoning or a reasoning summary, in
	// [Part.Reasoning].
	PartReasoning PartKind = "reasoning"
	// PartSealed is opaque provider state, in [Part.Sealed].
	PartSealed PartKind = "sealed"
	// PartRefusal is a refusal message from the model, in [Part.Text].
	PartRefusal PartKind = "refusal"
)

// Part is one piece of message content: a tagged union selected by Kind.
// Build parts with [Text], [Image], [ImageURL], [Document],
// [ToolResultText] and friends. The zero Part is invalid.
type Part struct {
	// Kind selects which of the fields below is meaningful.
	Kind PartKind `json:"kind"`
	// Text is the content of [PartText] and [PartRefusal] parts.
	Text string `json:"text,omitempty"`
	// Media is set for [PartImage] and [PartDocument].
	Media *Media `json:"media,omitempty"`
	// ToolCall is set for [PartToolCall].
	ToolCall *ToolCall `json:"tool_call,omitempty"`
	// ToolResult is set for [PartToolResult].
	ToolResult *ToolResult `json:"tool_result,omitempty"`
	// Reasoning is set for [PartReasoning].
	Reasoning *ReasoningText `json:"reasoning,omitempty"`
	// Sealed is set for [PartSealed].
	Sealed *Sealed `json:"sealed,omitempty"`
	// Cache, when set, marks a prompt-cache breakpoint after this part.
	// Providers without explicit caching ignore it.
	Cache *CacheControl `json:"cache,omitempty"`
}

// Media is an image or document. Exactly one of Data, URL and FileID is
// normally set.
type Media struct {
	// MIME is the media type, for example "image/png" or
	// "application/pdf". Required with Data.
	MIME string `json:"mime,omitempty"`
	// Data is the raw content.
	Data []byte `json:"data,omitempty"`
	// URL is a location the provider fetches itself.
	URL string `json:"url,omitempty"`
	// FileID refers to a file previously uploaded to the provider.
	FileID string `json:"file_id,omitempty"`
	// Title names a document, for providers that accept it.
	Title string `json:"title,omitempty"`
}

// ToolCall is a model's request to run a tool.
type ToolCall struct {
	// ID links the call to its [ToolResult]. Adapters synthesize one when
	// the provider sends none.
	ID string `json:"id"`
	// Name is the tool's name.
	Name string `json:"name"`
	// Arguments is the JSON object of arguments. It is the raw text the
	// model produced and may be invalid JSON if the model erred or the
	// output was cut off; use [ToolCall.Decode] to parse it.
	Arguments json.RawMessage `json:"arguments,omitempty"`
}

// Decode unmarshals the call's arguments into v. Empty arguments decode as
// an empty object.
func (c ToolCall) Decode(v any) error {
	args := c.Arguments
	if len(args) == 0 {
		args = json.RawMessage("{}")
	}
	if err := json.Unmarshal(args, v); err != nil {
		return fmt.Errorf("core: decoding arguments of tool call %q: %w", c.Name, err)
	}
	return nil
}

// ToolResult is the answer to a [ToolCall].
type ToolResult struct {
	// CallID is the [ToolCall.ID] this answers.
	CallID string `json:"call_id"`
	// Content is the result, normally one [PartText]; images are allowed
	// where the provider supports them.
	Content []Part `json:"content,omitempty"`
	// IsError marks a failed tool run.
	IsError bool `json:"is_error,omitempty"`
}

// ReasoningText is model reasoning shown to the caller.
type ReasoningText struct {
	// Text is the reasoning or its summary.
	Text string `json:"text"`
	// Summary is true when Text is a provider-generated summary rather
	// than the raw thinking.
	Summary bool `json:"summary,omitempty"`
}

// Sealed is provider state the caller cannot read but must send back to
// keep multi-turn reasoning and tool use working: thinking signatures,
// redacted or encrypted reasoning, thought signatures.
//
// Replay a sealed part byte for byte, only to a provider of the same
// Family. Adapters drop sealed parts of other families and may report a
// [Loss].
type Sealed struct {
	// Family names the wire family that produced the state, such as
	// "anthropic", "openai-responses" or "gemini".
	Family string `json:"family"`
	// Type is the family's own name for the state, such as "signature".
	Type string `json:"type,omitempty"`
	// Data is the opaque payload.
	Data string `json:"data"`
}

// CacheControl marks a prompt-cache breakpoint.
type CacheControl struct {
	// TTL is the requested lifetime; zero means the provider's default.
	TTL time.Duration `json:"ttl,omitempty"`
}

// Text returns a [PartText] part.
func Text(s string) Part { return Part{Kind: PartText, Text: s} }

// Image returns a [PartImage] part holding raw image bytes of the given
// MIME type.
func Image(mime string, data []byte) Part {
	return Part{Kind: PartImage, Media: &Media{MIME: mime, Data: data}}
}

// ImageURL returns a [PartImage] part the provider fetches from u.
func ImageURL(u string) Part {
	return Part{Kind: PartImage, Media: &Media{URL: u}}
}

// Document returns a [PartDocument] part holding raw bytes of the given
// MIME type (usually "application/pdf").
func Document(mime string, data []byte, title string) Part {
	return Part{Kind: PartDocument, Media: &Media{MIME: mime, Data: data, Title: title}}
}

// ToolCallPart returns a [PartToolCall] part, for replaying assistant
// history. args should be a JSON object.
func ToolCallPart(id, name string, args json.RawMessage) Part {
	return Part{Kind: PartToolCall, ToolCall: &ToolCall{ID: id, Name: name, Arguments: args}}
}

// ToolResultText returns a [PartToolResult] part answering the call with
// the given ID with plain text.
func ToolResultText(callID, text string, isError bool) Part {
	return Part{Kind: PartToolResult, ToolResult: &ToolResult{
		CallID: callID, Content: []Part{Text(text)}, IsError: isError,
	}}
}

// WithCache returns a copy of p with a prompt-cache breakpoint after it.
func (p Part) WithCache(c CacheControl) Part {
	p.Cache = &c
	return p
}

// Message is one turn of a conversation.
type Message struct {
	// Role is the author.
	Role Role `json:"role"`
	// Parts is the content in order.
	Parts []Part `json:"parts"`
}

// User returns a user message of plain text.
func User(text string) Message { return Message{Role: RoleUser, Parts: []Part{Text(text)}} }

// Assistant returns an assistant message of plain text.
func Assistant(text string) Message { return Message{Role: RoleAssistant, Parts: []Part{Text(text)}} }

// ToolKind says how a [Tool] is defined.
type ToolKind string

// The kinds of [Tool].
const (
	// ToolFunction is a function the caller runs; it has a JSON Schema.
	ToolFunction ToolKind = "function"
	// ToolBuiltin is a provider-hosted tool (web search, code execution)
	// described by Tool.Raw, sent as is.
	ToolBuiltin ToolKind = "builtin"
)

// Tool declares a tool the model may call. The zero Kind means
// [ToolFunction].
type Tool struct {
	// Kind is [ToolFunction] (default) or [ToolBuiltin].
	Kind ToolKind `json:"kind,omitempty"`
	// Name identifies the tool in [ToolCall.Name].
	Name string `json:"name"`
	// Description tells the model when to use the tool.
	Description string `json:"description,omitempty"`
	// Parameters is the JSON Schema of the arguments object.
	Parameters json.RawMessage `json:"parameters,omitempty"`
	// Strict asks the provider to enforce Parameters exactly, where
	// supported.
	Strict bool `json:"strict,omitempty"`
	// Raw is the provider-specific definition of a [ToolBuiltin] tool.
	Raw json.RawMessage `json:"raw,omitempty"`
}

// ToolChoiceMode is how the model may use tools.
type ToolChoiceMode string

// The tool choice modes.
const (
	// ToolChoiceAuto lets the model decide (the default).
	ToolChoiceAuto ToolChoiceMode = "auto"
	// ToolChoiceNone forbids tool calls.
	ToolChoiceNone ToolChoiceMode = "none"
	// ToolChoiceRequired demands some tool call.
	ToolChoiceRequired ToolChoiceMode = "required"
	// ToolChoiceTool demands a call to the tool named in
	// [ToolChoice.Name].
	ToolChoiceTool ToolChoiceMode = "tool"
)

// ToolChoice constrains tool use. A nil *ToolChoice means auto.
type ToolChoice struct {
	// Mode selects the constraint.
	Mode ToolChoiceMode `json:"mode"`
	// Name is the tool to call for [ToolChoiceTool].
	Name string `json:"name,omitempty"`
}

// ResponseFormatKind is the kind of output requested.
type ResponseFormatKind string

// The response format kinds.
const (
	// FormatText is free text (the default).
	FormatText ResponseFormatKind = "text"
	// FormatJSONObject asks for any valid JSON object.
	FormatJSONObject ResponseFormatKind = "json_object"
	// FormatJSONSchema asks for JSON matching [ResponseFormat.Schema].
	FormatJSONSchema ResponseFormatKind = "json_schema"
)

// ResponseFormat requests structured output.
type ResponseFormat struct {
	// Kind selects the format.
	Kind ResponseFormatKind `json:"kind"`
	// Name names the schema, for providers that require one.
	Name string `json:"name,omitempty"`
	// Schema is the JSON Schema for [FormatJSONSchema].
	Schema json.RawMessage `json:"schema,omitempty"`
	// Strict asks for exact schema enforcement, where supported.
	Strict bool `json:"strict,omitempty"`
}

// Effort is a coarse reasoning level.
type Effort string

// The reasoning efforts, from least to most.
const (
	EffortNone    Effort = "none"
	EffortMinimal Effort = "minimal"
	EffortLow     Effort = "low"
	EffortMedium  Effort = "medium"
	EffortHigh    Effort = "high"
	EffortXHigh   Effort = "xhigh"
)

// ReasoningConfig controls model reasoning. Adapters translate it to the
// provider's own knob and report a [Loss] where they must approximate.
// All fields are optional.
type ReasoningConfig struct {
	// Effort is the coarse level.
	Effort Effort `json:"effort,omitempty"`
	// BudgetTokens is an explicit thinking budget, for providers that take
	// one. It wins over Effort where both apply.
	BudgetTokens *int `json:"budget_tokens,omitempty"`
	// Enabled switches reasoning on or off explicitly; nil leaves it to
	// the provider.
	Enabled *bool `json:"enabled,omitempty"`
	// Summary asks for reasoning summaries.
	Summary bool `json:"summary,omitempty"`
	// IncludeEncrypted asks for sealed reasoning state so a stateless
	// caller can replay it.
	IncludeEncrypted bool `json:"include_encrypted,omitempty"`
	// Adaptive lets the model choose its own budget.
	Adaptive bool `json:"adaptive,omitempty"`
}

// Request is a provider-neutral model request. The zero value is not
// valid: Model and at least one message are required. A Request is not
// modified by providers and may be reused, but must not be mutated while a
// call that uses it is running.
type Request struct {
	// Model is the provider's model identifier. Required.
	Model string `json:"model"`
	// System is the system prompt parts.
	System []Part `json:"system,omitempty"`
	// Messages is the conversation. Required.
	Messages []Message `json:"messages"`
	// Tools declares the tools the model may call.
	Tools []Tool `json:"tools,omitempty"`
	// ToolChoice constrains tool use; nil means auto.
	ToolChoice *ToolChoice `json:"tool_choice,omitempty"`
	// ParallelToolCalls allows or forbids several calls per turn; nil
	// leaves it to the provider.
	ParallelToolCalls *bool `json:"parallel_tool_calls,omitempty"`
	// MaxOutputTokens caps the output; nil uses the adapter's default.
	MaxOutputTokens *int `json:"max_output_tokens,omitempty"`
	// Temperature, TopP, TopK, Stop and Seed are the usual sampling
	// controls; nil or empty leaves them to the provider.
	Temperature *float64 `json:"temperature,omitempty"`
	TopP        *float64 `json:"top_p,omitempty"`
	TopK        *int     `json:"top_k,omitempty"`
	Stop        []string `json:"stop,omitempty"`
	Seed        *int64   `json:"seed,omitempty"`
	// ResponseFormat requests structured output.
	ResponseFormat *ResponseFormat `json:"response_format,omitempty"`
	// Reasoning controls reasoning.
	Reasoning *ReasoningConfig `json:"reasoning,omitempty"`
	// CacheKey, ServiceTier and User are provider hints passed on where
	// the protocol has an equivalent.
	CacheKey    string `json:"cache_key,omitempty"`
	ServiceTier string `json:"service_tier,omitempty"`
	User        string `json:"user,omitempty"`
	// Metadata is passed on where the protocol has an equivalent.
	Metadata map[string]string `json:"metadata,omitempty"`
	// Extra holds provider-specific top-level body fields, sent as is
	// and overriding anything the adapter generated under the same key.
	// It is the escape hatch for features this package does not model;
	// it makes a request provider-specific.
	Extra map[string]json.RawMessage `json:"extra,omitempty"`
	// AllowLosses lets a call proceed when the provider cannot carry a
	// feature (a [SeverityReject] [Loss]). Without it the call fails with
	// a [*LossError].
	AllowLosses bool `json:"allow_losses,omitempty"`
}

// Validate reports the first structural problem in r as an [*Error] of
// kind [ErrorKindInvalidRequest]: a missing model or messages, a part whose
// fields do not match its kind, a tool without a name or a tool result
// without a call ID. It does not check anything provider-specific.
func (r *Request) Validate() error {
	if r == nil {
		return invalid("request is nil")
	}
	if r.Model == "" {
		return invalid("model is empty")
	}
	if len(r.Messages) == 0 {
		return invalid("no messages")
	}
	for i, p := range r.System {
		if err := p.validate(); err != nil {
			return invalid("system part %d: %v", i, err)
		}
	}
	for i, m := range r.Messages {
		if m.Role == "" {
			return invalid("message %d has no role", i)
		}
		for j, p := range m.Parts {
			if err := p.validate(); err != nil {
				return invalid("message %d part %d: %v", i, j, err)
			}
		}
	}
	for i, t := range r.Tools {
		if t.Name == "" {
			return invalid("tool %d has no name", i)
		}
	}
	if tc := r.ToolChoice; tc != nil && tc.Mode == ToolChoiceTool && tc.Name == "" {
		return invalid("tool choice \"tool\" without a name")
	}
	return nil
}

func invalid(format string, args ...any) error {
	return &Error{Kind: ErrorKindInvalidRequest, Message: fmt.Sprintf(format, args...)}
}

// validateError is a plain description used inside Validate.
type validateError string

func (e validateError) Error() string { return string(e) }

func (p Part) validate() error {
	var ok bool
	switch p.Kind {
	case PartText, PartRefusal:
		ok = true
	case PartImage, PartDocument:
		ok = p.Media != nil
	case PartToolCall:
		ok = p.ToolCall != nil && p.ToolCall.Name != ""
	case PartToolResult:
		ok = p.ToolResult != nil && p.ToolResult.CallID != ""
	case PartReasoning:
		ok = p.Reasoning != nil
	case PartSealed:
		ok = p.Sealed != nil
	default:
		return validateError("unknown part kind " + string(p.Kind))
	}
	if !ok {
		return validateError("part of kind " + string(p.Kind) + " is missing its content")
	}
	return nil
}
