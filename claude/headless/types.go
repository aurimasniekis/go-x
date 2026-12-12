package headless

import (
	"crypto/rand"
	"fmt"
)

// PermissionMode decides which tool calls run without asking
// (--permission-mode, Session.SetPermissionMode).
type PermissionMode string

// Permission modes. The CLI may add more; any string is passed through.
const (
	// PermissionDefault asks for anything not allowed by rules. CLI
	// 2.1.346 also lists it as "manual" in its help.
	PermissionDefault PermissionMode = "default"
	// PermissionAcceptEdits allows file edits without asking.
	PermissionAcceptEdits PermissionMode = "acceptEdits"
	// PermissionPlan lets Claude read and plan but not change anything.
	PermissionPlan PermissionMode = "plan"
	// PermissionAuto lets a classifier approve safe calls.
	PermissionAuto PermissionMode = "auto"
	// PermissionDontAsk denies whatever would need a prompt.
	PermissionDontAsk PermissionMode = "dontAsk"
	// PermissionBypass allows everything. Use it only in sandboxes.
	PermissionBypass PermissionMode = "bypassPermissions"
)

// PermissionPrompts says who answers permission prompts in print mode
// (--permission-prompts, CLI 2.1.259 or later).
type PermissionPrompts string

// Permission prompt targets.
const (
	// PromptsHost sends prompts to the host: WithPermissionHandler or
	// WithPermissionPromptTool. It is the CLI's default.
	PromptsHost PermissionPrompts = "host"
	// PromptsNone denies anything that would prompt.
	PromptsNone PermissionPrompts = "none"
)

// Effort is the reasoning effort (--effort).
type Effort string

// Effort levels.
const (
	EffortLow    Effort = "low"
	EffortMedium Effort = "medium"
	EffortHigh   Effort = "high"
	EffortXHigh  Effort = "xhigh"
	EffortMax    Effort = "max"
)

// SettingSource is a settings file layer that claude loads
// (--setting-sources).
type SettingSource string

// Setting sources.
const (
	// SourceUser is ~/.claude/settings.json (under CLAUDE_CONFIG_DIR).
	SourceUser SettingSource = "user"
	// SourceProject is .claude/settings.json in the project.
	SourceProject SettingSource = "project"
	// SourceLocal is .claude/settings.local.json in the project.
	SourceLocal SettingSource = "local"
)

// Thinking is an extended-thinking setting for WithThinking.
//
// Experimental: the --thinking flag is undocumented.
type Thinking string

// Thinking settings.
const (
	// ThinkingAdaptive lets the model decide when to think.
	ThinkingAdaptive Thinking = "adaptive"
	// ThinkingDisabled turns thinking off.
	ThinkingDisabled Thinking = "disabled"
)

// MCPServer configures an external MCP server for WithMCPServers, in the
// format of an "mcpServers" entry of an MCP configuration file.
type MCPServer struct {
	// Type is "stdio" (the default when Command is set), "sse" or
	// "http".
	Type string `json:"type,omitempty"`
	// Command, Args and Env start a stdio server.
	Command string            `json:"command,omitempty"`
	Args    []string          `json:"args,omitempty"`
	Env     map[string]string `json:"env,omitempty"`
	// URL and Headers reach an sse or http server.
	URL     string            `json:"url,omitempty"`
	Headers map[string]string `json:"headers,omitempty"`
}

// Agent defines a subagent for WithAgents.
type Agent struct {
	// Description says when to use the agent; required.
	Description string `json:"description"`
	// Prompt is the agent's system prompt; required.
	Prompt string `json:"prompt"`
	// Tools and DisallowedTools limit the agent's tools; nil inherits.
	Tools           []string `json:"tools,omitempty"`
	DisallowedTools []string `json:"disallowedTools,omitempty"`
	// Model is an alias ("sonnet", "opus", "haiku", "inherit") or a
	// model name.
	Model          string         `json:"model,omitempty"`
	Skills         []string       `json:"skills,omitempty"`
	MaxTurns       int            `json:"maxTurns,omitempty"`
	PermissionMode PermissionMode `json:"permissionMode,omitempty"`
	Effort         Effort         `json:"effort,omitempty"`
	InitialPrompt  string         `json:"initialPrompt,omitempty"`
	Background     bool           `json:"background,omitempty"`
}

// NewSessionID returns a random version 4 UUID, for WithSessionID and
// Prompt.UUID.
func NewSessionID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:16])
}

// isUUID reports whether s is a UUID in the 8-4-4-4-12 hex form.
func isUUID(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := range len(s) {
		switch i {
		case 8, 13, 18, 23:
			if s[i] != '-' {
				return false
			}
		default:
			if !isHex(s[i]) {
				return false
			}
		}
	}
	return true
}

func isHex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}
