package headless

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
)

// PermissionFunc decides whether a tool call may run. It is called for
// each permission prompt, in its own goroutine. ctx is canceled when the
// CLI withdraws the request or the session ends; the answer is then
// dropped. A returned error is sent to the CLI as the request's failure.
type PermissionFunc func(ctx context.Context, r PermissionRequest) (PermissionDecision, error)

// PermissionRequest is a permission prompt for a tool call.
type PermissionRequest struct {
	// ToolName is the tool, such as "Bash" or "mcp__docs__search".
	ToolName string `json:"tool_name"`
	// Input is the tool's input.
	Input json.RawMessage `json:"input"`
	// ToolUseID identifies the call.
	ToolUseID string `json:"tool_use_id"`
	// Suggestions are rule updates the CLI proposes, for example
	// "always allow this command"; pass them to Allow to apply them.
	Suggestions []PermissionUpdate `json:"permission_suggestions,omitempty"`
	// BlockedPath is the path that triggered the prompt, if any.
	BlockedPath string `json:"blocked_path,omitempty"`
	// DecisionReason explains why the CLI asks.
	DecisionReason string `json:"-"`
	// Title is the full prompt sentence, DisplayName a short name for
	// the action, Description a subtitle.
	Title       string `json:"title,omitempty"`
	DisplayName string `json:"display_name,omitempty"`
	Description string `json:"description,omitempty"`
	// AgentID is the subagent that made the call, empty for the main
	// conversation.
	AgentID string `json:"agent_id,omitempty"`
	// Raw is the whole request.
	Raw json.RawMessage `json:"-"`
}

// PermissionDecision is the answer to a PermissionRequest. Build it with
// [Allow] or [Deny].
type PermissionDecision struct {
	// Allow lets the call run.
	Allow bool
	// UpdatedInput replaces the tool's input when allowing; nil keeps it.
	UpdatedInput json.RawMessage
	// UpdatedPermissions are rule changes to apply when allowing.
	UpdatedPermissions []PermissionUpdate
	// Message tells Claude why the call was denied.
	Message string
	// Interrupt stops the turn when denying.
	Interrupt bool
}

// Allow returns a decision that lets the call run, with updatedInput
// replacing its input unless it is nil, and updates applied to the
// permission rules.
func Allow(updatedInput json.RawMessage, updates ...PermissionUpdate) PermissionDecision {
	return PermissionDecision{Allow: true, UpdatedInput: updatedInput, UpdatedPermissions: updates}
}

// Deny returns a decision that refuses the call with message, which
// Claude sees; with interrupt, the turn stops too. An empty message is
// replaced by one naming the tool, because the API rejects empty ones.
func Deny(message string, interrupt bool) PermissionDecision {
	return PermissionDecision{Message: message, Interrupt: interrupt}
}

// PermissionUpdate changes permission rules, as suggested in a
// PermissionRequest or returned with Allow.
type PermissionUpdate struct {
	// Type is "addRules", "replaceRules", "removeRules", "setMode",
	// "addDirectories" or "removeDirectories".
	Type string `json:"type"`
	// Rules and Behavior ("allow", "deny" or "ask") go with the *Rules
	// types.
	Rules    []PermissionRule `json:"rules,omitempty"`
	Behavior string           `json:"behavior,omitempty"`
	// Mode goes with "setMode".
	Mode PermissionMode `json:"mode,omitempty"`
	// Directories go with the *Directories types.
	Directories []string `json:"directories,omitempty"`
	// Destination is where the change is kept: "session" (the default
	// when empty), "localSettings", "projectSettings" or "userSettings".
	Destination string `json:"destination,omitempty"`
}

// PermissionRule matches tool calls: a tool name, and optionally what
// within the tool, such as "npm test" for Bash. An empty RuleContent
// matches every use of the tool.
type PermissionRule struct {
	ToolName    string `json:"toolName"`
	RuleContent string `json:"ruleContent,omitempty"`
}

// WithPermissionHandler answers permission prompts with fn, over the
// control protocol (--permission-prompt-tool stdio). It conflicts with
// WithPermissionPromptTool. Rules (WithAllowedTools, settings) and the
// permission mode still decide first; fn sees only what would prompt.
func WithPermissionHandler(fn PermissionFunc) Option {
	return func(c *config) { c.permission = fn }
}

// answerPermission handles a can_use_tool request.
func (s *Session) answerPermission(ctx context.Context, raw json.RawMessage) (any, error) {
	fn := s.cfg.permission
	if fn == nil {
		return nil, fmt.Errorf("%w: no permission handler", errUnsupportedRequest)
	}
	req := PermissionRequest{Raw: raw}
	if err := json.Unmarshal(raw, &req); err != nil {
		return nil, fmt.Errorf("headless: can_use_tool request: %w", err)
	}
	var reason struct {
		DecisionReason json.RawMessage `json:"decision_reason"`
	}
	_ = json.Unmarshal(raw, &reason)
	req.DecisionReason = rawText(reason.DecisionReason)

	d, err := fn(ctx, req)
	if err != nil {
		return nil, err
	}
	if !d.Allow {
		msg := d.Message
		if strings.TrimSpace(msg) == "" {
			msg = "Permission to use " + req.ToolName + " has been denied."
		}
		out := map[string]any{"behavior": "deny", "message": msg}
		if d.Interrupt {
			out["interrupt"] = true
		}
		return out, nil
	}
	input := d.UpdatedInput
	if input == nil {
		input = req.Input
	}
	if input == nil {
		input = json.RawMessage(`{}`)
	}
	out := map[string]any{"behavior": "allow", "updatedInput": input}
	if len(d.UpdatedPermissions) > 0 {
		updates := make([]PermissionUpdate, len(d.UpdatedPermissions))
		for i, u := range d.UpdatedPermissions {
			if u.Destination == "" {
				u.Destination = "session"
			}
			updates[i] = u
		}
		out["updatedPermissions"] = updates
	}
	return out, nil
}

// rawText returns a JSON string's value, or other JSON as text.
func rawText(raw json.RawMessage) string {
	if len(raw) == 0 || string(raw) == "null" {
		return ""
	}
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	return string(raw)
}
