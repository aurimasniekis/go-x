package headless

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/aurimasniekis/go-x/claude/hooks"
)

// HookEvent names a point in the agent loop where hooks run. It is an
// alias of [hooks.HookEvent], so values are interchangeable with
// claude/hooks. The constants list the events known to this package; the
// CLI adds more, and any name is passed through.
type HookEvent = hooks.HookEvent

// Hook events. Those that claude/hooks also defines are re-exported from
// it.
const (
	HookPreToolUse                     = hooks.HookPreToolUse
	HookPostToolUse                    = hooks.HookPostToolUse
	HookPostToolUseFailure   HookEvent = "PostToolUseFailure"
	HookPermissionRequest              = hooks.HookPermissionRequest
	HookPermissionDenied     HookEvent = "PermissionDenied"
	HookUserPromptSubmit               = hooks.HookUserPromptSubmit
	HookUserPromptExpansion  HookEvent = "UserPromptExpansion"
	HookNotification                   = hooks.HookNotification
	HookStop                           = hooks.HookStop
	HookStopFailure                    = hooks.HookStopFailure
	HookSubagentStart        HookEvent = "SubagentStart"
	HookSubagentStop                   = hooks.HookSubagentStop
	HookPreCompact                     = hooks.HookPreCompact
	HookPostCompact          HookEvent = "PostCompact"
	HookSessionStart                   = hooks.HookSessionStart
	HookSessionEnd                     = hooks.HookSessionEnd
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

// HookInput is what a hook receives: the common fields are decoded and
// Raw holds the whole input. It is an alias of [hooks.HookInput].
type HookInput = hooks.HookInput

// HookOutput is a hook's answer. The zero HookOutput lets things continue
// unchanged. It is an alias of [hooks.HookOutput].
type HookOutput = hooks.HookOutput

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
