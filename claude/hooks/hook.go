package hooks

import (
	"context"
	"encoding/json"
	"fmt"
)

// HookEvent names a point in a Claude Code session where hooks run. Any
// name is passed through; the constants list the events this package gives
// special treatment or that interactive hosts usually handle.
type HookEvent string

// Hook events.
const (
	HookPreToolUse        HookEvent = "PreToolUse"
	HookPostToolUse       HookEvent = "PostToolUse"
	HookPermissionRequest HookEvent = "PermissionRequest"
	HookUserPromptSubmit  HookEvent = "UserPromptSubmit"
	HookNotification      HookEvent = "Notification"
	HookStop              HookEvent = "Stop"
	HookStopFailure       HookEvent = "StopFailure"
	HookSubagentStop      HookEvent = "SubagentStop"
	HookPreCompact        HookEvent = "PreCompact"
	HookSessionStart      HookEvent = "SessionStart"
	HookSessionEnd        HookEvent = "SessionEnd"
)

// HookFunc handles one hook call for a session. ctx ends when the client
// goes away or the server stops. A returned error is reported to the
// command; for a PermissionRequest it becomes a deny.
type HookFunc func(ctx context.Context, session string, in HookInput) (HookOutput, error)

// HookInput is what Claude Code writes to a hook command's stdin. The
// common fields are decoded; Raw holds the whole input.
type HookInput struct {
	Event          HookEvent `json:"hook_event_name"`
	SessionID      string    `json:"session_id"`
	TranscriptPath string    `json:"transcript_path"`
	CWD            string    `json:"cwd"`
	PermissionMode string    `json:"permission_mode,omitempty"`
	// ToolName, ToolInput, ToolResponse and ToolUseID are set for tool
	// events.
	ToolName     string          `json:"tool_name,omitempty"`
	ToolInput    json.RawMessage `json:"tool_input,omitempty"`
	ToolResponse json.RawMessage `json:"tool_response,omitempty"`
	ToolUseID    string          `json:"tool_use_id,omitempty"`
	// Prompt is set for UserPromptSubmit.
	Prompt string `json:"prompt,omitempty"`
	// AgentID and AgentType name the subagent the hook fires in.
	AgentID   string `json:"agent_id,omitempty"`
	AgentType string `json:"agent_type,omitempty"`
	// Raw is the whole input as received.
	Raw json.RawMessage `json:"-"`
}

// ParseHookInput decodes a hook's stdin. It returns an error wrapping
// [ErrMalformed] when raw is not a JSON object.
func ParseHookInput(raw []byte) (HookInput, error) {
	var in HookInput
	if err := json.Unmarshal(raw, &in); err != nil {
		return HookInput{}, fmt.Errorf("%w: hook input: %w", ErrMalformed, err)
	}
	in.Raw = append(json.RawMessage(nil), raw...)
	return in, nil
}

// HookOutput is a hook's answer, written to stdout. The zero HookOutput
// lets things continue unchanged.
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
	// HookSpecific is the event-specific "hookSpecificOutput" object.
	HookSpecific json.RawMessage `json:"hookSpecificOutput,omitempty"`
}

// permissionOutput builds the PermissionRequest answer for behavior.
func permissionOutput(behavior, msg string) HookOutput {
	d := map[string]string{"behavior": behavior}
	if msg != "" {
		d["message"] = msg
	}
	b, _ := json.Marshal(map[string]any{ //nolint:errchkjson // maps of strings cannot fail
		"hookEventName": string(HookPermissionRequest),
		"decision":      d,
	})
	return HookOutput{HookSpecific: b}
}

// DenyPermission answers a PermissionRequest with a deny; msg is shown to
// Claude as the reason.
func DenyPermission(msg string) HookOutput { return permissionOutput("deny", msg) }

// AllowPermission answers a PermissionRequest with an allow.
func AllowPermission() HookOutput { return permissionOutput("allow", "") }
