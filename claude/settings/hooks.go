package settings

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/aurimasniekis/go-x/claude/settings/internal/jsonobj"
)

// HookEvent names a point in a Claude Code session where hooks run. It is
// a key of [Hooks].
type HookEvent string

// Hook events documented by Claude Code (verified against 2.1.346).
const (
	HookSessionStart         HookEvent = "SessionStart"
	HookSetup                HookEvent = "Setup"
	HookUserPromptSubmit     HookEvent = "UserPromptSubmit"
	HookUserPromptExpansion  HookEvent = "UserPromptExpansion"
	HookPreSkillShellCommand HookEvent = "PreSkillShellCommand"
	HookPreToolUse           HookEvent = "PreToolUse"
	HookPermissionRequest    HookEvent = "PermissionRequest"
	HookPermissionDenied     HookEvent = "PermissionDenied"
	HookPostToolUse          HookEvent = "PostToolUse"
	HookPostToolUseFailure   HookEvent = "PostToolUseFailure"
	HookPostToolBatch        HookEvent = "PostToolBatch"
	HookNotification         HookEvent = "Notification"
	HookMessageDisplay       HookEvent = "MessageDisplay"
	HookSubagentStart        HookEvent = "SubagentStart"
	HookSubagentStop         HookEvent = "SubagentStop"
	HookTaskCreated          HookEvent = "TaskCreated"
	HookTaskCompleted        HookEvent = "TaskCompleted"
	HookStop                 HookEvent = "Stop"
	HookStopFailure          HookEvent = "StopFailure"
	HookInterrupt            HookEvent = "Interrupt"
	HookTeammateIdle         HookEvent = "TeammateIdle"
	HookInstructionsLoaded   HookEvent = "InstructionsLoaded"
	HookConfigChange         HookEvent = "ConfigChange"
	HookCwdChanged           HookEvent = "CwdChanged"
	HookDirectoryAdded       HookEvent = "DirectoryAdded"
	HookFileChanged          HookEvent = "FileChanged"
	HookWorktreeCreate       HookEvent = "WorktreeCreate"
	HookWorktreeRemove       HookEvent = "WorktreeRemove"
	HookPreCompact           HookEvent = "PreCompact"
	HookPostCompact          HookEvent = "PostCompact"
	HookPreModelSwitch       HookEvent = "PreModelSwitch"
	HookPostModelSwitch      HookEvent = "PostModelSwitch"
	HookElicitation          HookEvent = "Elicitation"
	HookElicitationResult    HookEvent = "ElicitationResult"
	HookSessionEnd           HookEvent = "SessionEnd"
)

// KnownHookEvents returns every documented hook event, in session order.
// The slice is new on every call.
func KnownHookEvents() []HookEvent {
	return []HookEvent{
		HookSessionStart, HookSetup, HookUserPromptSubmit, HookUserPromptExpansion,
		HookPreSkillShellCommand, HookPreToolUse, HookPermissionRequest, HookPermissionDenied,
		HookPostToolUse, HookPostToolUseFailure, HookPostToolBatch, HookNotification,
		HookMessageDisplay, HookSubagentStart, HookSubagentStop, HookTaskCreated,
		HookTaskCompleted, HookStop, HookStopFailure, HookInterrupt, HookTeammateIdle,
		HookInstructionsLoaded, HookConfigChange, HookCwdChanged, HookDirectoryAdded,
		HookFileChanged, HookWorktreeCreate, HookWorktreeRemove, HookPreCompact,
		HookPostCompact, HookPreModelSwitch, HookPostModelSwitch, HookElicitation,
		HookElicitationResult, HookSessionEnd,
	}
}

// matcherIgnored reports whether Claude Code ignores the matcher of e.
func matcherIgnored(e HookEvent) bool {
	switch e { //nolint:exhaustive // only the events without matcher support
	case HookUserPromptSubmit, HookPostToolBatch, HookStop, HookTeammateIdle, HookTaskCreated,
		HookTaskCompleted, HookWorktreeCreate, HookWorktreeRemove, HookMessageDisplay, HookCwdChanged:
		return true
	}
	return false
}

// ifAllowed reports whether a hook's "if" field is evaluated on e.
func ifAllowed(e HookEvent) bool {
	switch e { //nolint:exhaustive // only the tool events evaluate "if"
	case HookPreToolUse, HookPostToolUse, HookPostToolUseFailure, HookPermissionRequest,
		HookPermissionDenied, HookPreSkillShellCommand:
		return true
	}
	return false
}

// HookType is the kind of a hook handler.
type HookType string

// Hook handler types.
const (
	// HookCommand runs a shell command, or a program with Args.
	HookCommand HookType = "command"
	// HookHTTP posts the event to a URL.
	HookHTTP HookType = "http"
	// HookMCPTool calls a tool on a configured MCP server.
	HookMCPTool HookType = "mcp_tool"
	// HookPrompt asks a model for a single-turn decision.
	HookPrompt HookType = "prompt"
	// HookAgent runs a subagent to decide. Claude Code marks agent hooks
	// experimental.
	HookAgent HookType = "agent"
)

// Hook is one hook handler. Which fields apply depends on Type; setting
// a field of another type is a validation error.
//
// Keys without a typed field round-trip through Extra. Not safe for
// concurrent mutation.
type Hook struct {
	// Type is the handler kind. Required.
	Type HookType `json:"type"`
	// If is one permission rule, such as "Bash(git *)", that filters when
	// the hook runs. Only tool events evaluate it.
	If string `json:"if,omitempty"`
	// Timeout is the number of seconds before the hook is canceled; zero
	// means Claude Code's default.
	Timeout int `json:"timeout,omitempty"`
	// StatusMessage is shown while the hook runs.
	StatusMessage string `json:"statusMessage,omitempty"`
	// Once removes the hook after its first successful run. Honoured in
	// skill frontmatter only.
	Once bool `json:"once,omitempty"`
	// OnFailure is "continue" or "block": whether the triggering action
	// goes ahead when the hook fails. Not for prompt and agent hooks.
	OnFailure string `json:"onFailure,omitempty"`

	// Command is the shell command, or with Args the executable.
	// Required for command hooks. Quote arguments with [ShellQuote].
	Command string `json:"command,omitempty"`
	// Args, when set, runs Command directly with these arguments and no
	// shell.
	Args []string `json:"args,omitempty"`
	// Async runs the command in the background.
	Async bool `json:"async,omitempty"`
	// AsyncRewake runs the command in the background and wakes Claude
	// when it exits with code 2.
	AsyncRewake bool `json:"asyncRewake,omitempty"`
	// Shell is "bash" or "powershell".
	Shell string `json:"shell,omitempty"`

	// URL receives the POST of an http hook. Required for http hooks.
	URL string `json:"url,omitempty"`
	// Headers are extra HTTP headers; values may reference variables
	// listed in AllowedEnvVars.
	Headers map[string]string `json:"headers,omitempty"`
	// AllowedEnvVars lists the variables header values may interpolate.
	AllowedEnvVars []string `json:"allowedEnvVars,omitempty"`

	// Server is the MCP server of an mcp_tool hook. Required for them.
	Server string `json:"server,omitempty"`
	// Tool is the MCP tool to call. Required for mcp_tool hooks.
	Tool string `json:"tool,omitempty"`
	// Input is the tool's arguments as a JSON object.
	Input json.RawMessage `json:"input,omitempty"`

	// Prompt is the prompt of a prompt or agent hook. Required for them.
	Prompt string `json:"prompt,omitempty"`
	// Model is the model of a prompt or agent hook.
	Model string `json:"model,omitempty"`

	// Extra holds every other key as raw JSON. It must not hold a typed
	// key.
	Extra map[string]json.RawMessage `json:"-"`
}

// MarshalJSON encodes h with sorted keys, Extra included.
func (h Hook) MarshalJSON() ([]byte, error) {
	type plain Hook
	return jsonobj.Marshal((*plain)(&h), h.Extra)
}

// UnmarshalJSON decodes a hook handler; unknown keys go to Extra. It
// returns an error wrapping [ErrSyntax] for malformed input.
func (h *Hook) UnmarshalJSON(data []byte) error {
	type plain Hook
	var v plain
	extra, err := jsonobj.Unmarshal(data, &v)
	if err != nil {
		return fmt.Errorf("%w: hook: %w", ErrSyntax, err)
	}
	v.Extra = extra
	*h = Hook(v)
	return nil
}

// validate reports problems with h, a handler of event e, at path at.
func (h *Hook) validate(ps *problems, at string, e HookEvent) {
	has := func(name string, set bool, types ...HookType) {
		if set && !slices.Contains(types, h.Type) {
			ps.addf(field(at, name), ErrConflict, "%s is not a field of %q hooks", name, h.Type)
		}
	}
	required := func(name string, set bool) {
		if !set {
			ps.addf(field(at, name), ErrInvalid, "%q hooks need %s", h.Type, name)
		}
	}
	switch h.Type {
	case HookCommand:
		required("command", h.Command != "")
	case HookHTTP:
		required("url", h.URL != "")
	case HookMCPTool:
		required("server", h.Server != "")
		required("tool", h.Tool != "")
	case HookPrompt, HookAgent:
		required("prompt", h.Prompt != "")
	case "":
		ps.addf(field(at, "type"), ErrInvalid, "hook type is required")
	default:
		ps.addf(field(at, "type"), ErrInvalid, "unknown hook type %q", h.Type)
	}
	if h.Type != "" && h.Type.known() {
		has("command", h.Command != "", HookCommand)
		has("args", h.Args != nil, HookCommand)
		has("async", h.Async, HookCommand)
		has("asyncRewake", h.AsyncRewake, HookCommand)
		has("shell", h.Shell != "", HookCommand)
		has("url", h.URL != "", HookHTTP)
		has("headers", h.Headers != nil, HookHTTP)
		has("allowedEnvVars", h.AllowedEnvVars != nil, HookHTTP)
		has("server", h.Server != "", HookMCPTool)
		has("tool", h.Tool != "", HookMCPTool)
		has("input", len(h.Input) > 0, HookMCPTool)
		has("prompt", h.Prompt != "", HookPrompt, HookAgent)
		has("model", h.Model != "", HookPrompt, HookAgent)
		has("onFailure", h.OnFailure != "", HookCommand, HookHTTP, HookMCPTool)
	}
	if h.If != "" {
		if !ifAllowed(e) {
			ps.addf(field(at, "if"), ErrInvalid, "%s does not evaluate \"if\"; the hook would never run", e)
		} else if err := checkRuleSyntax(h.If); err != nil {
			ps.add(field(at, "if"), err)
		}
	}
	if h.Timeout < 0 {
		ps.addf(field(at, "timeout"), ErrInvalid, "negative timeout %d", h.Timeout)
	}
	if v := h.OnFailure; v != "" && v != "continue" && v != "block" {
		ps.addf(field(at, "onFailure"), ErrInvalid, "value %q, want \"continue\" or \"block\"", v)
	}
	if v := h.Shell; v != "" && v != "bash" && v != "powershell" {
		ps.addf(field(at, "shell"), ErrInvalid, "value %q, want \"bash\" or \"powershell\"", v)
	}
	if len(h.Input) > 0 {
		if _, err := jsonobj.Object(h.Input); err != nil {
			ps.addf(field(at, "input"), ErrInvalid, "input must be a JSON object")
		}
	}
	checkExtra(ps, at, h.Extra, jsonobj.Keys[Hook](), nil)
}

// known reports whether t is a documented hook type.
func (t HookType) known() bool {
	switch t {
	case HookCommand, HookHTTP, HookMCPTool, HookPrompt, HookAgent:
		return true
	}
	return false
}

// MatcherGroup is one entry of an event's hook list: the handlers that
// run when Matcher matches.
//
// Matcher "*", "" or absent matches everything; letters, digits, '_',
// '-', spaces, ',' and '|' match exact names; anything else is an
// unanchored JavaScript regular expression.
//
// Keys without a typed field round-trip through Extra. Not safe for
// concurrent mutation.
type MatcherGroup struct {
	// Matcher filters when the hooks run.
	Matcher string `json:"matcher,omitempty"`
	// Hooks are the handlers.
	Hooks []Hook `json:"hooks"`
	// Extra holds every other key as raw JSON.
	Extra map[string]json.RawMessage `json:"-"`
}

// MarshalJSON encodes g with sorted keys, Extra included.
func (g MatcherGroup) MarshalJSON() ([]byte, error) {
	type plain MatcherGroup
	if g.Hooks == nil {
		g.Hooks = []Hook{}
	}
	return jsonobj.Marshal((*plain)(&g), g.Extra)
}

// UnmarshalJSON decodes a matcher group; unknown keys go to Extra. It
// returns an error wrapping [ErrSyntax] for malformed input.
func (g *MatcherGroup) UnmarshalJSON(data []byte) error {
	type plain MatcherGroup
	var v plain
	extra, err := jsonobj.Unmarshal(data, &v)
	if err != nil {
		return fmt.Errorf("%w: matcher group: %w", ErrSyntax, err)
	}
	v.Extra = extra
	*g = MatcherGroup(v)
	return nil
}

// Hooks maps hook events to their matcher groups: the hooks object of a
// settings file, agent or skill.
type Hooks map[HookEvent][]MatcherGroup

// Add appends hooks to the group of event with exactly this matcher,
// creating the group at the end if there is none. A hook equal to one
// already in the group (same JSON) is skipped, so Add is idempotent.
//
// Add on a nil Hooks panics, like any write to a nil map: initialise it
// first (Hooks{}).
func (h Hooks) Add(event HookEvent, matcher string, hooks ...Hook) {
	if h == nil {
		panic("settings: Add on nil Hooks")
	}
	groups := h[event]
	i := slices.IndexFunc(groups, func(g MatcherGroup) bool { return g.Matcher == matcher })
	if i < 0 {
		groups = append(groups, MatcherGroup{Matcher: matcher})
		i = len(groups) - 1
	}
	g := &groups[i]
	for _, hk := range hooks {
		if !slices.ContainsFunc(g.Hooks, func(x Hook) bool { return sameHook(x, hk) }) {
			g.Hooks = append(g.Hooks, cloneHook(hk))
		}
	}
	h[event] = groups
}

// sameHook reports whether a and b encode to the same JSON.
func sameHook(a, b Hook) bool {
	ja, errA := jsonobj.Encode(a)
	jb, errB := jsonobj.Encode(b)
	if errA != nil || errB != nil {
		return false
	}
	return jsonobj.Equal(ja, jb)
}

// validate reports problems with h at path at.
func (h Hooks) validate(ps *problems, at string) {
	for _, e := range sortedKeys(h) {
		ep := field(at, string(e))
		if !slices.Contains(KnownHookEvents(), e) {
			ps.addf(ep, ErrUnknownHookEvent, "%q", e)
		}
		for i, g := range h[e] {
			gp := index(ep, i)
			if g.Matcher != "" && g.Matcher != "*" && matcherIgnored(e) {
				ps.addf(field(gp, "matcher"), ErrInvalid, "%s ignores matchers", e)
			}
			if len(g.Hooks) == 0 {
				ps.addf(field(gp, "hooks"), ErrInvalid, "matcher group without hooks")
			}
			for j := range g.Hooks {
				g.Hooks[j].validate(ps, index(field(gp, "hooks"), j), e)
			}
			checkExtra(ps, gp, g.Extra, jsonobj.Keys[MatcherGroup](), nil)
		}
	}
}

// cloneHooks returns a deep copy of h, or nil when it is empty.
func cloneHooks(h Hooks) Hooks {
	if len(h) == 0 {
		return nil
	}
	out := make(Hooks, len(h))
	for e, groups := range h {
		cp := make([]MatcherGroup, len(groups))
		for i, g := range groups {
			cp[i] = MatcherGroup{Matcher: g.Matcher, Extra: jsonobj.Clone(g.Extra)}
			for _, hk := range g.Hooks {
				cp[i].Hooks = append(cp[i].Hooks, cloneHook(hk))
			}
		}
		out[e] = cp
	}
	return out
}

// cloneHook returns a deep copy of h.
func cloneHook(h Hook) Hook {
	h.Args = slices.Clone(h.Args)
	h.Headers = cloneMap(h.Headers)
	h.AllowedEnvVars = slices.Clone(h.AllowedEnvVars)
	h.Input = slices.Clone(h.Input)
	h.Extra = jsonobj.Clone(h.Extra)
	return h
}

// cloneMap returns a copy of m, or nil when it is empty.
func cloneMap[V any](m map[string]V) map[string]V {
	if len(m) == 0 {
		return nil
	}
	out := make(map[string]V, len(m))
	for k, v := range m {
		out[k] = v
	}
	return out
}
