package headless

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Message is one line of claude's stream-json output, decoded. The
// concrete types are pointers to the message types of this package, such
// as [*AssistantMessage] and [*Result]; types this package does not know
// decode as [*Unknown] and system subtypes it does not know as [*System],
// so new CLI versions never break decoding.
type Message interface {
	// Type returns the wire type, such as "assistant" or "result".
	Type() string
	// Raw returns the line exactly as received, so fields this package
	// does not decode are never lost. Callers must not modify it.
	Raw() json.RawMessage
	isMessage()
}

// Message types, the "type" field of each line.
const (
	TypeSystem            = "system"
	TypeAssistant         = "assistant"
	TypeUser              = "user"
	TypeResult            = "result"
	TypeStreamEvent       = "stream_event"
	TypeRateLimitEvent    = "rate_limit_event"
	TypePromptSuggestion  = "prompt_suggestion"
	TypeConversationReset = "conversation_reset"
)

// Subtypes of system messages. Subtype values stay open strings: new CLI
// versions add more, which decode as [*System].
const (
	SubtypeInit                = "init"
	SubtypeAPIRetry            = "api_retry"
	SubtypePermissionDenied    = "permission_denied"
	SubtypeCompactBoundary     = "compact_boundary"
	SubtypeSessionStateChanged = "session_state_changed"
	SubtypeTaskStarted         = "task_started"
	SubtypeTaskProgress        = "task_progress"
	SubtypeTaskNotification    = "task_notification"
	SubtypeTaskUpdated         = "task_updated"
	SubtypeHookStarted         = "hook_started"
	SubtypeHookProgress        = "hook_progress"
	SubtypeHookResponse        = "hook_response"
)

// Subtypes of result messages.
const (
	ResultSuccess                         = "success"
	ResultErrorMaxTurns                   = "error_max_turns"
	ResultErrorDuringExecution            = "error_during_execution"
	ResultErrorMaxBudgetUSD               = "error_max_budget_usd"
	ResultErrorMaxStructuredOutputRetries = "error_max_structured_output_retries"
)

var (
	errNotObject   = errors.New("not a JSON object")
	errUnknownType = errors.New("unknown message type")
)

// Decode decodes one line of stream-json output. It keeps a copy of line,
// which Raw returns.
//
// It returns a [*DecodeError] if line is not a JSON object. A message of
// an unknown type decodes as [*Unknown], an unknown system subtype as
// [*System], and a known type whose fields have an unexpected shape falls
// back to the same, without an error.
func Decode(line []byte) (Message, error) {
	raw := bytes.Clone(line)
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || trimmed[0] != '{' {
		return nil, &DecodeError{Line: raw, Err: errNotObject}
	}
	var head struct {
		Type    string `json:"type"`
		Subtype string `json:"subtype"`
	}
	if err := json.Unmarshal(raw, &head); err != nil {
		return nil, &DecodeError{Line: raw, Err: err}
	}
	m, err := decodeTyped(head.Type, head.Subtype, raw)
	if err != nil {
		if head.Type == TypeSystem {
			return decodeSystem(raw), nil
		}
		return decodeUnknown(head.Type, raw), nil
	}
	return m, nil
}

// decodeTyped decodes the known message types; it returns errUnknownType
// for others.
func decodeTyped(typ, subtype string, raw []byte) (Message, error) {
	switch typ {
	case TypeSystem:
		switch subtype {
		case SubtypeInit:
			return decodeAs[SystemInit](raw)
		case SubtypeAPIRetry:
			return decodeAs[APIRetry](raw)
		case SubtypePermissionDenied:
			return decodeAs[PermissionDenied](raw)
		case SubtypeCompactBoundary:
			return decodeAs[CompactBoundary](raw)
		case SubtypeSessionStateChanged:
			return decodeAs[SessionStateChanged](raw)
		case SubtypeTaskStarted, SubtypeTaskProgress, SubtypeTaskNotification, SubtypeTaskUpdated:
			return decodeAs[TaskEvent](raw)
		case SubtypeHookStarted, SubtypeHookProgress, SubtypeHookResponse:
			return decodeAs[HookLifecycle](raw)
		}
		return nil, errUnknownType
	case TypeAssistant:
		return decodeAssistant(raw)
	case TypeUser:
		return decodeUser(raw)
	case TypeResult:
		return decodeResult(raw)
	case TypeStreamEvent:
		return decodeAs[StreamEvent](raw)
	case TypeRateLimitEvent:
		return decodeAs[RateLimitEvent](raw)
	case TypePromptSuggestion:
		return decodeAs[PromptSuggestion](raw)
	case TypeConversationReset:
		return decodeAs[ConversationReset](raw)
	}
	return nil, errUnknownType
}

// rawSetter is implemented by every message type.
type rawSetter interface {
	Message
	setRaw(raw json.RawMessage)
}

// decodeAs unmarshals raw into a new T and keeps raw.
func decodeAs[T any, P interface {
	*T
	rawSetter
}](raw []byte) (Message, error) {
	p := P(new(T))
	if err := json.Unmarshal(raw, p); err != nil {
		return nil, fmt.Errorf("headless: decode %T: %w", p, err)
	}
	p.setRaw(raw)
	return p, nil
}

func decodeSystem(raw []byte) Message {
	m := &System{}
	_ = json.Unmarshal(raw, m)
	m.raw = raw
	return m
}

func decodeUnknown(typ string, raw []byte) Message {
	m := &Unknown{Kind: typ, raw: raw}
	_ = json.Unmarshal(raw, m)
	return m
}

// Common holds the fields every message carries.
type Common struct {
	// UUID identifies the message.
	UUID string `json:"uuid,omitempty"`
	// SessionID is the session the message belongs to.
	SessionID string `json:"session_id,omitempty"`
}

// System is a system message whose subtype has no type of its own, such
// as "status", "files_persisted" or a subtype added after this package.
type System struct {
	Common
	// Subtype is the wire subtype.
	Subtype string `json:"subtype"`
	raw     json.RawMessage
}

// SystemInit is the system message that opens every turn: what the
// session runs with.
type SystemInit struct {
	Common
	CWD            string          `json:"cwd"`
	Model          string          `json:"model"`
	PermissionMode string          `json:"permissionMode"`
	APIKeySource   string          `json:"apiKeySource,omitempty"`
	OutputStyle    string          `json:"output_style,omitempty"`
	Tools          []string        `json:"tools"`
	SlashCommands  []string        `json:"slash_commands,omitempty"`
	MCPServers     []MCPServerInfo `json:"mcp_servers,omitempty"`
	// CLIVersion is claude_code_version, such as "2.1.346".
	CLIVersion string `json:"claude_code_version,omitempty"`
	// Capabilities lists protocol features of the CLI, such as
	// "interrupt_receipt_v1" (since 2.1.205).
	Capabilities []string `json:"capabilities,omitempty"`
	// Skills, Agents, Plugins and MCPServerErrors are kept as JSON; their
	// shapes have changed between CLI versions.
	Skills          json.RawMessage `json:"skills,omitempty"`
	Agents          json.RawMessage `json:"agents,omitempty"`
	Plugins         json.RawMessage `json:"plugins,omitempty"`
	MCPServerErrors json.RawMessage `json:"mcp_server_errors,omitempty"`
	raw             json.RawMessage
}

// MCPServerInfo is an MCP server as the init message lists it.
type MCPServerInfo struct {
	Name   string `json:"name"`
	Status string `json:"status"`
}

// Has reports whether the CLI announced the capability, such as
// "interrupt_receipt_v1". Prefer it to version checks for feature
// detection.
func (m *SystemInit) Has(capability string) bool {
	return slices.Contains(m.Capabilities, capability)
}

// Version parses CLIVersion. It returns an error wrapping
// [ErrInvalidVersion] when the CLI did not report a version.
func (m *SystemInit) Version() (Version, error) {
	return ParseVersion(m.CLIVersion)
}

// APIRetry reports that an API request failed and will be retried.
type APIRetry struct {
	Common
	Attempt      int    `json:"attempt"`
	MaxRetries   int    `json:"max_retries"`
	RetryDelayMS int64  `json:"retry_delay_ms"`
	ErrorStatus  int    `json:"error_status"`
	Error        string `json:"error"`
	raw          json.RawMessage
}

// PermissionDenied reports a tool call that permissions refused.
type PermissionDenied struct {
	Common
	ToolName       string `json:"tool_name"`
	ToolUseID      string `json:"tool_use_id"`
	Message        string `json:"message"`
	DecisionReason string `json:"decision_reason,omitempty"`
	raw            json.RawMessage
}

// CompactBoundary marks where the conversation was compacted.
type CompactBoundary struct {
	Common
	Metadata struct {
		Trigger   string `json:"trigger"`
		PreTokens int64  `json:"pre_tokens"`
	} `json:"compact_metadata"`
	raw json.RawMessage
}

// Session states reported by [SessionStateChanged].
const (
	StateIdle           = "idle"
	StateRunning        = "running"
	StateRequiresAction = "requires_action"
)

// SessionStateChanged reports that the session became idle, started
// running or waits for an answer to a request (StateIdle, StateRunning,
// StateRequiresAction).
type SessionStateChanged struct {
	Common
	State string `json:"state"`
	// HostOnly is sdk_host_only: the CLI sent the message only because
	// this package asked for state events. Such messages are not
	// delivered to callers.
	HostOnly bool `json:"sdk_host_only,omitempty"`
	raw      json.RawMessage
}

// TaskEvent reports a background task (a subagent or a shell) starting,
// making progress, finishing or changing; Subtype says which.
type TaskEvent struct {
	Common
	Subtype     string `json:"subtype"`
	TaskID      string `json:"task_id"`
	TaskType    string `json:"task_type,omitempty"`
	ToolUseID   string `json:"tool_use_id,omitempty"`
	Description string `json:"description,omitempty"`
	Status      string `json:"status,omitempty"`
	Summary     string `json:"summary,omitempty"`
	OutputFile  string `json:"output_file,omitempty"`
	raw         json.RawMessage
}

// HookLifecycle reports a hook starting, making progress or finishing
// (sent with WithHookEvents); Subtype says which.
type HookLifecycle struct {
	Common
	Subtype   string `json:"subtype"`
	HookID    string `json:"hook_id,omitempty"`
	HookName  string `json:"hook_name,omitempty"`
	HookEvent string `json:"hook_event,omitempty"`
	Outcome   string `json:"outcome,omitempty"`
	raw       json.RawMessage
}

// AssistantMessage is a message from the model, or from a subagent when
// ParentToolUseID is set.
type AssistantMessage struct {
	Common
	// ID is the API message ID; partial messages of one API message share
	// it.
	ID         string
	Model      string
	Content    []ContentBlock
	StopReason string
	Usage      Usage
	// ParentToolUseID is the tool call of the subagent that produced the
	// message; empty for the main conversation.
	ParentToolUseID string
	// Error is set when the request failed: "rate_limit",
	// "authentication_failed", "billing_error" and others.
	Error string
	raw   json.RawMessage
}

// Text returns the text of all text blocks, joined.
func (m *AssistantMessage) Text() string {
	return joinText(m.Content)
}

// Thinking returns the text of each [ThinkingBlock], in order. Redacted
// thinking ([RedactedThinkingBlock]) has no readable text and is not
// included; [AssistantMessage.RedactedThinking] counts it.
func (m *AssistantMessage) Thinking() []string {
	var out []string
	for _, b := range m.Content {
		if t, ok := b.(ThinkingBlock); ok {
			out = append(out, t.Thinking)
		}
	}
	return out
}

// RedactedThinking returns the number of [RedactedThinkingBlock]s in the
// message: reasoning that the API returned encrypted.
func (m *AssistantMessage) RedactedThinking() int {
	n := 0
	for _, b := range m.Content {
		if _, ok := b.(RedactedThinkingBlock); ok {
			n++
		}
	}
	return n
}

// ToolUses returns the tool calls in the message.
func (m *AssistantMessage) ToolUses() []ToolUseBlock {
	var out []ToolUseBlock
	for _, b := range m.Content {
		if t, ok := b.(ToolUseBlock); ok {
			out = append(out, t)
		}
	}
	return out
}

func joinText(blocks []ContentBlock) string {
	var b strings.Builder
	for _, block := range blocks {
		if t, ok := block.(TextBlock); ok {
			b.WriteString(t.Text)
		}
	}
	return b.String()
}

type apiMessage struct {
	ID         string          `json:"id"`
	Model      string          `json:"model"`
	Content    json.RawMessage `json:"content"`
	StopReason string          `json:"stop_reason"`
	Usage      Usage           `json:"usage"`
}

func decodeAssistant(raw []byte) (Message, error) {
	var w struct {
		Common
		Message         apiMessage `json:"message"`
		ParentToolUseID string     `json:"parent_tool_use_id"`
		Error           string     `json:"error"`
	}
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil, fmt.Errorf("headless: decode message: %w", err)
	}
	content, err := decodeBlocks(w.Message.Content)
	if err != nil {
		return nil, err
	}
	return &AssistantMessage{
		Common: w.Common, ID: w.Message.ID, Model: w.Message.Model, Content: content,
		StopReason: w.Message.StopReason, Usage: w.Message.Usage,
		ParentToolUseID: w.ParentToolUseID, Error: w.Error, raw: raw,
	}, nil
}

// UserMessage is a user message in the output: tool results the CLI sends
// back to the model, or prompts echoed with WithReplayUserMessages.
type UserMessage struct {
	Common
	Content         []ContentBlock
	ParentToolUseID string
	// ToolUseResult is the tool's structured result, when the message
	// carries one.
	ToolUseResult json.RawMessage
	// IsReplay is true for prompts echoed by WithReplayUserMessages.
	IsReplay bool
	raw      json.RawMessage
}

// Text returns the text of all text blocks, joined.
func (m *UserMessage) Text() string {
	return joinText(m.Content)
}

func decodeUser(raw []byte) (Message, error) {
	var w struct {
		Common
		Message struct {
			Content json.RawMessage `json:"content"`
		} `json:"message"`
		ParentToolUseID string          `json:"parent_tool_use_id"`
		ToolUseResult   json.RawMessage `json:"tool_use_result"`
		IsReplay        bool            `json:"isReplay"`
	}
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil, fmt.Errorf("headless: decode message: %w", err)
	}
	content, err := decodeBlocks(w.Message.Content)
	if err != nil {
		return nil, err
	}
	return &UserMessage{
		Common: w.Common, Content: content, ParentToolUseID: w.ParentToolUseID,
		ToolUseResult: w.ToolUseResult, IsReplay: w.IsReplay, raw: raw,
	}, nil
}

// Usage counts the tokens of a request or a run.
type Usage struct {
	InputTokens              int64  `json:"input_tokens"`
	OutputTokens             int64  `json:"output_tokens"`
	CacheCreationInputTokens int64  `json:"cache_creation_input_tokens,omitempty"`
	CacheReadInputTokens     int64  `json:"cache_read_input_tokens,omitempty"`
	ServiceTier              string `json:"service_tier,omitempty"`
}

// ModelUsage is the usage and cost of one model in a run.
type ModelUsage struct {
	InputTokens              int64   `json:"inputTokens"`
	OutputTokens             int64   `json:"outputTokens"`
	CacheReadInputTokens     int64   `json:"cacheReadInputTokens"`
	CacheCreationInputTokens int64   `json:"cacheCreationInputTokens"`
	WebSearchRequests        int64   `json:"webSearchRequests"`
	CostUSD                  float64 `json:"costUSD"`
	ContextWindow            int64   `json:"contextWindow,omitempty"`
	MaxOutputTokens          int64   `json:"maxOutputTokens,omitempty"`
}

// PermissionDenial is a tool call that was refused during a run.
type PermissionDenial struct {
	ToolName  string          `json:"tool_name"`
	ToolUseID string          `json:"tool_use_id"`
	ToolInput json.RawMessage `json:"tool_input,omitempty"`
}

// Result ends a turn. A result ends a turn, not necessarily the process:
// background tasks can start another turn.
//
// IsError can be true even when Subtype is ResultSuccess, for example
// when the API failed (APIErrorStatus 429 for rate limits).
type Result struct {
	Common
	Subtype       string  `json:"subtype"`
	IsError       bool    `json:"is_error"`
	Result        string  `json:"result"`
	DurationMS    int64   `json:"duration_ms"`
	DurationAPIMS int64   `json:"duration_api_ms"`
	NumTurns      int     `json:"num_turns"`
	StopReason    string  `json:"stop_reason,omitempty"`
	TotalCostUSD  float64 `json:"total_cost_usd"`
	// TurnCostUSD is the cost of this turn alone. A [Session] sets it on the
	// results it delivers: TotalCostUSD is the cost of the whole session, so
	// the turn's cost is the difference from the previous result's total
	// (the first result's own total). A total below the previous one means
	// the CLI reports a cost per turn, and TurnCostUSD is then TotalCostUSD.
	// It is not part of the CLI's output, and zero for a result from
	// [Decode].
	TurnCostUSD float64 `json:"-"`
	Usage       Usage   `json:"usage"`
	// ModelUsage is keyed by model name.
	ModelUsage        map[string]ModelUsage `json:"modelUsage,omitempty"`
	PermissionDenials []PermissionDenial    `json:"permission_denials,omitempty"`
	// StructuredOutput is the JSON that matched WithJSONSchema.
	StructuredOutput json.RawMessage `json:"structured_output,omitempty"`
	// Errors explains error subtypes; entries that are not strings are
	// kept as their JSON text.
	Errors         []string `json:"-"`
	APIErrorStatus int      `json:"api_error_status,omitempty"`
	TerminalReason string   `json:"terminal_reason,omitempty"`
	raw            json.RawMessage
}

func decodeResult(raw []byte) (Message, error) {
	type plain Result
	r := &Result{raw: raw}
	var w struct {
		*plain
		Errors []json.RawMessage `json:"errors"`
	}
	w.plain = (*plain)(r)
	if err := json.Unmarshal(raw, &w); err != nil {
		return nil, fmt.Errorf("headless: decode message: %w", err)
	}
	for _, e := range w.Errors {
		var s string
		if json.Unmarshal(e, &s) != nil {
			s = string(e)
		}
		r.Errors = append(r.Errors, s)
	}
	return r, nil
}

// Err returns a [*ResultError] when IsError is set, and nil otherwise.
func (m *Result) Err() error {
	if !m.IsError {
		return nil
	}
	return &ResultError{Result: m, Subtype: m.Subtype, Errors: m.Errors, APIErrorStatus: m.APIErrorStatus}
}

// RateLimited reports whether the result is an error caused by a rate
// limit (API status 429).
func (m *Result) RateLimited() bool {
	return m.IsError && m.APIErrorStatus == 429
}

// ResultError reports a result with is_error set: a turn that hit a limit
// (Subtype ResultErrorMaxTurns, ResultErrorMaxBudgetUSD, ...), failed
// during execution, or failed in the API (Subtype ResultSuccess with an
// APIErrorStatus). Run returns it together with the *Result; Query,
// Session.Ask and Session.Wait return it too.
type ResultError struct {
	Result         *Result
	Subtype        string
	Errors         []string
	APIErrorStatus int
}

// Error picks the most informative text: Errors, the result text, the
// subtype or the API status.
func (e *ResultError) Error() string {
	text := "unknown error"
	switch {
	case len(e.Errors) > 0:
		text = strings.Join(e.Errors, "; ")
	case e.Result != nil && strings.TrimSpace(e.Result.Result) != "":
		text = strings.TrimSpace(e.Result.Result)
	case e.Subtype != "" && e.Subtype != ResultSuccess:
		text = e.Subtype
	case e.APIErrorStatus != 0:
		text = "API error (HTTP " + strconv.Itoa(e.APIErrorStatus) + ")"
	}
	return "headless: error result: " + text
}

// StreamEvent is a raw API streaming event, sent with
// WithPartialMessages.
type StreamEvent struct {
	Common
	// Event is the API event, such as a content_block_delta.
	Event           json.RawMessage `json:"event"`
	ParentToolUseID string          `json:"parent_tool_use_id,omitempty"`
	raw             json.RawMessage
}

// TextDelta returns the text of a content_block_delta event with a
// text_delta, and false for any other event.
func (m *StreamEvent) TextDelta() (string, bool) {
	var e struct {
		Type  string `json:"type"`
		Delta struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"delta"`
	}
	if json.Unmarshal(m.Event, &e) != nil || e.Type != "content_block_delta" || e.Delta.Type != "text_delta" {
		return "", false
	}
	return e.Delta.Text, true
}

// RateLimitEvent reports the state of the account's rate limits.
type RateLimitEvent struct {
	Common
	Info RateLimitInfo `json:"rate_limit_info"`
	raw  json.RawMessage
}

// RateLimitInfo describes one rate limit. Status is "allowed",
// "allowed_warning" or "rejected"; ResetsAt is a Unix time in seconds.
type RateLimitInfo struct {
	Status        string  `json:"status"`
	ResetsAt      int64   `json:"resetsAt,omitempty"`
	RateLimitType string  `json:"rateLimitType,omitempty"`
	Utilization   float64 `json:"utilization,omitempty"`
}

// PromptSuggestion is a predicted next prompt, sent after each turn with
// WithPromptSuggestions.
type PromptSuggestion struct {
	Common
	Suggestion string `json:"suggestion"`
	raw        json.RawMessage
}

// ConversationReset reports that the conversation was cleared and a new
// one started.
type ConversationReset struct {
	Common
	NewConversationID string `json:"new_conversation_id,omitempty"`
	raw               json.RawMessage
}

// Unknown is a message of a type this package does not know, or one whose
// fields did not have the expected shape.
type Unknown struct {
	Common
	// Kind is the wire type.
	Kind string `json:"-"`
	raw  json.RawMessage
}

// Type returns "system".
func (m *System) Type() string { return TypeSystem }

// Raw returns the line as received.
func (m *System) Raw() json.RawMessage { return m.raw }

func (*System) isMessage() {}

// Type returns "system".
func (m *SystemInit) Type() string { return TypeSystem }

// Raw returns the line as received.
func (m *SystemInit) Raw() json.RawMessage { return m.raw }

func (m *SystemInit) setRaw(r json.RawMessage) { m.raw = r }

func (*SystemInit) isMessage() {}

// Type returns "system".
func (m *APIRetry) Type() string { return TypeSystem }

// Raw returns the line as received.
func (m *APIRetry) Raw() json.RawMessage { return m.raw }

func (m *APIRetry) setRaw(r json.RawMessage) { m.raw = r }

func (*APIRetry) isMessage() {}

// Type returns "system".
func (m *PermissionDenied) Type() string { return TypeSystem }

// Raw returns the line as received.
func (m *PermissionDenied) Raw() json.RawMessage { return m.raw }

func (m *PermissionDenied) setRaw(r json.RawMessage) { m.raw = r }

func (*PermissionDenied) isMessage() {}

// Type returns "system".
func (m *CompactBoundary) Type() string { return TypeSystem }

// Raw returns the line as received.
func (m *CompactBoundary) Raw() json.RawMessage { return m.raw }

func (m *CompactBoundary) setRaw(r json.RawMessage) { m.raw = r }

func (*CompactBoundary) isMessage() {}

// Type returns "system".
func (m *SessionStateChanged) Type() string { return TypeSystem }

// Raw returns the line as received.
func (m *SessionStateChanged) Raw() json.RawMessage { return m.raw }

func (m *SessionStateChanged) setRaw(r json.RawMessage) { m.raw = r }

func (*SessionStateChanged) isMessage() {}

// Type returns "system".
func (m *TaskEvent) Type() string { return TypeSystem }

// Raw returns the line as received.
func (m *TaskEvent) Raw() json.RawMessage { return m.raw }

func (m *TaskEvent) setRaw(r json.RawMessage) { m.raw = r }

func (*TaskEvent) isMessage() {}

// Type returns "system".
func (m *HookLifecycle) Type() string { return TypeSystem }

// Raw returns the line as received.
func (m *HookLifecycle) Raw() json.RawMessage { return m.raw }

func (m *HookLifecycle) setRaw(r json.RawMessage) { m.raw = r }

func (*HookLifecycle) isMessage() {}

// Type returns "assistant".
func (m *AssistantMessage) Type() string { return TypeAssistant }

// Raw returns the line as received.
func (m *AssistantMessage) Raw() json.RawMessage { return m.raw }

func (*AssistantMessage) isMessage() {}

// Type returns "user".
func (m *UserMessage) Type() string { return TypeUser }

// Raw returns the line as received.
func (m *UserMessage) Raw() json.RawMessage { return m.raw }

func (*UserMessage) isMessage() {}

// Type returns "result".
func (m *Result) Type() string { return TypeResult }

// Raw returns the line as received.
func (m *Result) Raw() json.RawMessage { return m.raw }

func (*Result) isMessage() {}

// Type returns "stream_event".
func (m *StreamEvent) Type() string { return TypeStreamEvent }

// Raw returns the line as received.
func (m *StreamEvent) Raw() json.RawMessage { return m.raw }

func (m *StreamEvent) setRaw(r json.RawMessage) { m.raw = r }

func (*StreamEvent) isMessage() {}

// Type returns "rate_limit_event".
func (m *RateLimitEvent) Type() string { return TypeRateLimitEvent }

// Raw returns the line as received.
func (m *RateLimitEvent) Raw() json.RawMessage { return m.raw }

func (m *RateLimitEvent) setRaw(r json.RawMessage) { m.raw = r }

func (*RateLimitEvent) isMessage() {}

// Type returns "prompt_suggestion".
func (m *PromptSuggestion) Type() string { return TypePromptSuggestion }

// Raw returns the line as received.
func (m *PromptSuggestion) Raw() json.RawMessage { return m.raw }

func (m *PromptSuggestion) setRaw(r json.RawMessage) { m.raw = r }

func (*PromptSuggestion) isMessage() {}

// Type returns "conversation_reset".
func (m *ConversationReset) Type() string { return TypeConversationReset }

// Raw returns the line as received.
func (m *ConversationReset) Raw() json.RawMessage { return m.raw }

func (m *ConversationReset) setRaw(r json.RawMessage) { m.raw = r }

func (*ConversationReset) isMessage() {}

// Type returns Kind.
func (m *Unknown) Type() string { return m.Kind }

// Raw returns the line as received.
func (m *Unknown) Raw() json.RawMessage { return m.raw }

func (*Unknown) isMessage() {}
