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

// PermissionRule matches tool calls: a tool name, and optionally what
// within the tool, such as "go test:*" for Bash. An empty RuleContent
// matches every use of the tool.
type PermissionRule struct {
	ToolName    string `json:"toolName"`
	RuleContent string `json:"ruleContent,omitempty"`
}

// PermissionUpdate changes permission rules, as returned with
// [AllowPermissionWith] in a PermissionRequest answer.
type PermissionUpdate struct {
	// Type is "addRules", "replaceRules", "removeRules", "setMode",
	// "addDirectories" or "removeDirectories".
	Type string `json:"type"`
	// Rules and Behavior ("allow", "deny" or "ask") go with the *Rules
	// types.
	Rules    []PermissionRule `json:"rules,omitempty"`
	Behavior string           `json:"behavior,omitempty"`
	// Mode goes with "setMode", for example "acceptEdits".
	Mode string `json:"mode,omitempty"`
	// Directories go with the *Directories types.
	Directories []string `json:"directories,omitempty"`
	// Destination is where the change is kept: "session" (used when
	// empty), "localSettings", "projectSettings" or "userSettings".
	Destination string `json:"destination,omitempty"`
}

// AllowRules returns an update that adds allow rules for the rest of the
// session, so Claude Code lets later matching requests through itself.
func AllowRules(rules ...PermissionRule) PermissionUpdate {
	return PermissionUpdate{Type: "addRules", Behavior: "allow", Rules: rules, Destination: "session"}
}

// AllowPermissionWith answers a PermissionRequest with an allow that also
// applies updates to the permission rules, and replaces the tool's input
// with updatedInput unless it is nil. An update without a Destination goes
// to the session. If updatedInput is not valid JSON the answer is a deny
// ("hooks: invalid updatedInput"), never an allow of the original input.
func AllowPermissionWith(updatedInput json.RawMessage, updates ...PermissionUpdate) HookOutput {
	d := map[string]any{"behavior": "allow"}
	if updatedInput != nil {
		d["updatedInput"] = updatedInput
	}
	if len(updates) > 0 {
		us := make([]PermissionUpdate, len(updates))
		for i, u := range updates {
			if u.Destination == "" {
				u.Destination = "session"
			}
			us[i] = u
		}
		d["updatedPermissions"] = us
	}
	b, err := json.Marshal(map[string]any{
		"hookEventName": string(HookPermissionRequest),
		"decision":      d,
	})
	if err != nil { // invalid updatedInput: fail closed
		return DenyPermission("hooks: invalid updatedInput")
	}
	return HookOutput{HookSpecific: b}
}
