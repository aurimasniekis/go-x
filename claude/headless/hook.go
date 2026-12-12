package headless

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// HookEvent names a point in the agent loop where hooks run. The
// constants list the events known to this package; the CLI adds more, and
// any name is passed through.
type HookEvent string

// Hook events.
const (
	HookPreToolUse           HookEvent = "PreToolUse"
	HookPostToolUse          HookEvent = "PostToolUse"
	HookPostToolUseFailure   HookEvent = "PostToolUseFailure"
	HookPermissionRequest    HookEvent = "PermissionRequest"
	HookPermissionDenied     HookEvent = "PermissionDenied"
	HookUserPromptSubmit     HookEvent = "UserPromptSubmit"
	HookUserPromptExpansion  HookEvent = "UserPromptExpansion"
	HookNotification         HookEvent = "Notification"
	HookStop                 HookEvent = "Stop"
	HookStopFailure          HookEvent = "StopFailure"
	HookSubagentStart        HookEvent = "SubagentStart"
	HookSubagentStop         HookEvent = "SubagentStop"
	HookPreCompact           HookEvent = "PreCompact"
	HookPostCompact          HookEvent = "PostCompact"
	HookSessionStart         HookEvent = "SessionStart"
	HookSessionEnd           HookEvent = "SessionEnd"
	HookSetup                HookEvent = "Setup"
	HookTeammateIdle         HookEvent = "TeammateIdle"
	HookTaskCreated          HookEvent = "TaskCreated"
	HookTaskCompleted        HookEvent = "TaskCompleted"
	HookElicitation          HookEvent = "Elicitation"
	HookElicitationResult    HookEvent = "ElicitationResult"
	HookConfigChange         HookEvent = "ConfigChange"
	HookInstructionsLoaded   HookEvent = "InstructionsLoaded"
	HookWorktreeCreate       HookEvent = "WorktreeCreate"
	HookWorktreeRemove       HookEvent = "WorktreeRemove"
	HookCwdChanged           HookEvent = "CwdChanged"
	HookFileChanged          HookEvent = "FileChanged"
	HookDirectoryAdded       HookEvent = "DirectoryAdded"
	HookMessageDisplay       HookEvent = "MessageDisplay"
	HookPreSkillShellCommand HookEvent = "PreSkillShellCommand"
	HookInterrupt            HookEvent = "Interrupt"
)

// HookFunc runs when its hook fires, in its own goroutine. ctx is
// canceled when the CLI withdraws the request or the session ends; the
// answer is then dropped. A returned error is sent to the CLI as the
// hook's failure.
type HookFunc func(ctx context.Context, in HookInput) (HookOutput, error)

// HookInput is what a hook receives. The common fields are decoded; Raw
// holds the event-specific rest.
type HookInput struct {
	Event          HookEvent `json:"hook_event_name"`
	SessionID      string    `json:"session_id"`
	TranscriptPath string    `json:"transcript_path"`
	CWD            string    `json:"cwd"`
	PermissionMode string    `json:"permission_mode,omitempty"`
	// ToolName, ToolInput, ToolResponse and ToolUseID are set for the
	// tool events.
	ToolName     string          `json:"tool_name,omitempty"`
	ToolInput    json.RawMessage `json:"tool_input,omitempty"`
	ToolResponse json.RawMessage `json:"tool_response,omitempty"`
	ToolUseID    string          `json:"tool_use_id,omitempty"`
	// Prompt is set for UserPromptSubmit.
	Prompt string `json:"prompt,omitempty"`
	// AgentID and AgentType name the subagent the hook fires in.
	AgentID   string `json:"agent_id,omitempty"`
	AgentType string `json:"agent_type,omitempty"`
	// Raw is the whole input.
	Raw json.RawMessage `json:"-"`
}

// HookOutput is a hook's answer. The zero HookOutput lets things continue
// unchanged.
type HookOutput struct {
	// Continue false stops Claude after the hook; StopReason says why.
	Continue   *bool  `json:"continue,omitempty"`
	StopReason string `json:"stopReason,omitempty"`
	// SuppressOutput hides the hook's output from the transcript.
	SuppressOutput bool `json:"suppressOutput,omitempty"`
	// Decision "block" blocks the action; Reason tells Claude why.
	Decision string `json:"decision,omitempty"`
	Reason   string `json:"reason,omitempty"`
	// SystemMessage is a warning shown to the user.
	SystemMessage string `json:"systemMessage,omitempty"`
	// HookSpecific is the event-specific "hookSpecificOutput" object,
	// such as {"hookEventName":"PreToolUse","permissionDecision":"deny"}.
	HookSpecific json.RawMessage `json:"hookSpecificOutput,omitempty"`
}

// HookOption configures one hook of WithHook.
type HookOption func(*hookRegistration)

// HookTimeout sets how long the CLI waits for the hook; the CLI's
// default is 60 seconds.
func HookTimeout(d time.Duration) HookOption {
	return func(h *hookRegistration) { h.timeout = d }
}

// hookRegistration is one WithHook.
type hookRegistration struct {
	event   HookEvent
	matcher string
	fn      HookFunc
	timeout time.Duration
}

// WithHook runs fn when event fires for calls that match matcher: a tool
// name pattern such as "Bash" or "Write|Edit" for tool events, "" for
// all. Hooks travel in the initialize request. Repeated calls add hooks.
func WithHook(event HookEvent, matcher string, fn HookFunc, opts ...HookOption) Option {
	return func(c *config) {
		if fn == nil {
			c.invalid("nil hook for %s", event)
			return
		}
		h := hookRegistration{event: event, matcher: matcher, fn: fn}
		for _, o := range opts {
			o(&h)
		}
		c.hooks = append(c.hooks, h)
	}
}

// hookID is the callback ID of the i-th hook.
func hookID(i int) string { return fmt.Sprintf("hook_%d", i) }

// hooksPayload returns the "hooks" field of the initialize request.
func (c *config) hooksPayload() map[HookEvent][]map[string]any {
	if len(c.hooks) == 0 {
		return nil
	}
	out := map[HookEvent][]map[string]any{}
	for i, h := range c.hooks {
		m := map[string]any{"matcher": nil, "hookCallbackIds": []string{hookID(i)}}
		if h.matcher != "" {
			m["matcher"] = h.matcher
		}
		if h.timeout > 0 {
			m["timeout"] = h.timeout.Seconds()
		}
		out[h.event] = append(out[h.event], m)
	}
	return out
}

// answerHook handles a hook_callback request.
func (s *Session) answerHook(ctx context.Context, raw json.RawMessage) (any, error) {
	var req struct {
		CallbackID string          `json:"callback_id"`
		Input      json.RawMessage `json:"input"`
		ToolUseID  string          `json:"tool_use_id"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, fmt.Errorf("headless: hook_callback request: %w", err)
	}
	var fn HookFunc
	for i, h := range s.cfg.hooks {
		if hookID(i) == req.CallbackID {
			fn = h.fn
		}
	}
	if fn == nil {
		return nil, fmt.Errorf("%w: no hook %q", errUnsupportedRequest, req.CallbackID)
	}
	in := HookInput{Raw: req.Input}
	if len(req.Input) > 0 {
		if err := json.Unmarshal(req.Input, &in); err != nil {
			return nil, fmt.Errorf("headless: hook input: %w", err)
		}
	}
	if in.ToolUseID == "" {
		in.ToolUseID = req.ToolUseID
	}
	return fn(ctx, in)
}
