package settings

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/aurimasniekis/go-x/claude/settings/internal/jsonobj"
)

// Settings is a Claude Code settings.json document: user, project,
// local or --settings scope. Typed fields cover the keys this package
// validates or merges; every other key round-trips through Extra.
//
// Pointer fields (*bool, *int) mark keys whose false or zero value must
// be written explicitly; write new(true) or new(false). The zero
// Settings is an empty document. A Settings is not safe for concurrent
// mutation; [Settings.Clone] it to share.
type Settings struct {
	// Model is the default model, an alias such as "opus" or a full name.
	Model string `json:"model,omitempty"`
	// EffortLevel is "low", "medium", "high" or "xhigh".
	EffortLevel string `json:"effortLevel,omitempty"`
	// FallbackModel names up to three models to use, in order, when the
	// main model is unavailable. Merging replaces it whole.
	FallbackModel []string `json:"fallbackModel,omitempty"`
	// OutputStyle selects an output style by name.
	OutputStyle string `json:"outputStyle,omitempty"`
	// Env sets environment variables for the session and its tools.
	// Never put credentials here: settings files are persisted, and a
	// value here overrides the process environment. Validation reports
	// the variables [Auth] sets (ANTHROPIC_API_KEY, ANTHROPIC_AUTH_TOKEN,
	// ANTHROPIC_BASE_URL, CLAUDE_CODE_OAUTH_TOKEN) as [ErrConflict]; use
	// Auth instead.
	Env map[string]string `json:"env,omitempty"`
	// Permissions holds permission rules and the default mode.
	Permissions *Permissions `json:"permissions,omitempty"`
	// Hooks are the lifecycle hooks.
	Hooks Hooks `json:"hooks,omitempty"`
	// DisableAllHooks turns off every hook and the status line.
	DisableAllHooks *bool `json:"disableAllHooks,omitempty"`
	// StatusLine renders a custom status line.
	StatusLine *StatusLine `json:"statusLine,omitempty"`
	// SubagentStatusLine renders a status line for subagents.
	SubagentStatusLine *StatusLine `json:"subagentStatusLine,omitempty"`
	// APIKeyHelper is a shell command that prints an API key.
	APIKeyHelper string `json:"apiKeyHelper,omitempty"`
	// Sandbox configures the Bash sandbox.
	Sandbox *Sandbox `json:"sandbox,omitempty"`
	// AutoMode adds rules to the auto mode classifier. User, managed or
	// --settings scope only: Profile.Render reports it in project and
	// local settings.
	AutoMode *AutoMode `json:"autoMode,omitempty"`
	// EnableAllProjectMCPServers approves every server in the project's
	// .mcp.json.
	EnableAllProjectMCPServers *bool `json:"enableAllProjectMcpServers,omitempty"`
	// EnabledMCPJSONServers approves these servers of .mcp.json.
	EnabledMCPJSONServers []string `json:"enabledMcpjsonServers,omitempty"`
	// DisabledMCPJSONServers rejects these servers of .mcp.json.
	DisabledMCPJSONServers []string `json:"disabledMcpjsonServers,omitempty"`
	// AutoMemoryEnabled turns auto memory on or off.
	AutoMemoryEnabled *bool `json:"autoMemoryEnabled,omitempty"`
	// AutoMemoryDirectory moves the auto memory directory.
	AutoMemoryDirectory string `json:"autoMemoryDirectory,omitempty"`
	// SkipDangerousModePermissionPrompt skips the confirmation before
	// bypassPermissions mode. User, local or managed scope:
	// Profile.Render reports it in project settings.
	SkipDangerousModePermissionPrompt *bool `json:"skipDangerousModePermissionPrompt,omitempty"`
	// SkipAutoPermissionPrompt skips the one-time auto mode notice.
	SkipAutoPermissionPrompt *bool `json:"skipAutoPermissionPrompt,omitempty"`
	// TUI is the renderer: "default" (classic, keeps terminal scrollback)
	// or "fullscreen".
	TUI string `json:"tui,omitempty"`
	// Theme is a theme name such as "dark", or "custom:<slug>".
	Theme string `json:"theme,omitempty"`
	// CleanupPeriodDays is how long transcripts are kept.
	CleanupPeriodDays *int `json:"cleanupPeriodDays,omitempty"`

	// Extra holds every other key as raw JSON, for example
	// "enabledPlugins" or "language". It must not hold a typed key, and
	// validation reports keys Claude Code does not document
	// ([ErrUnknownKey]).
	Extra map[string]json.RawMessage `json:"-"`
}

// ParseSettings decodes a settings.json document. Unknown keys, at every
// level that has an Extra field, are kept. It does not validate; see
// [Settings.Validate]. It returns an error wrapping [ErrSyntax] if data
// is not a JSON object or a known key has the wrong type.
func ParseSettings(data []byte) (*Settings, error) {
	var s Settings
	if err := s.UnmarshalJSON(data); err != nil {
		return nil, err
	}
	return &s, nil
}

// MarshalJSON encodes s as one JSON object with sorted keys, Extra
// included. It fails only if an Extra value is not valid JSON.
func (s Settings) MarshalJSON() ([]byte, error) {
	type plain Settings
	return jsonobj.Marshal((*plain)(&s), s.Extra)
}

// UnmarshalJSON decodes a settings object into s, replacing its content;
// unknown keys go to Extra. It returns an error wrapping [ErrSyntax] for
// malformed input.
func (s *Settings) UnmarshalJSON(data []byte) error {
	type plain Settings
	var v plain
	extra, err := jsonobj.Unmarshal(data, &v)
	if err != nil {
		return fmt.Errorf("%w: settings: %w", ErrSyntax, err)
	}
	v.Extra = extra
	*s = Settings(v)
	return nil
}

// Clone returns a deep copy of s. A nil s gives nil.
func (s *Settings) Clone() *Settings {
	if s == nil {
		return nil
	}
	return MergeSettings(s)
}

// Validate reports every problem Claude Code would reject or silently
// skip in any scope: malformed permission rules, unknown modes and enum values,
// unknown hook events, hook handlers missing required fields or carrying
// fields of another type, invalid environment names, credential
// variables in Env, Extra keys that duplicate typed fields or that
// Claude Code does not document.
//
// It returns nil or the problems joined with errors.Join, each a
// [*ValidationError] wrapping [ErrInvalid] and a specific sentinel. Use
// [Problems] to list them. A nil s is valid. Keys Claude Code ignores in
// some scopes only, such as AutoMode in project settings, are checked by
// [Profile.Render], which knows the scope.
func (s *Settings) Validate() error {
	var ps problems
	s.validate(&ps, "")
	return ps.err()
}

// validate reports problems with s at path at.
func (s *Settings) validate(ps *problems, at string) {
	if s == nil {
		return
	}
	switch s.EffortLevel {
	case "", "low", "medium", "high", "xhigh":
	default:
		ps.addf(field(at, "effortLevel"), ErrInvalid, "unknown effort level %q", s.EffortLevel)
	}
	if len(s.FallbackModel) > 3 {
		ps.addf(field(at, "fallbackModel"), ErrInvalid, "%d models, at most 3", len(s.FallbackModel))
	}
	for i, m := range s.FallbackModel {
		if m == "" {
			ps.addf(index(field(at, "fallbackModel"), i), ErrInvalid, "empty model name")
		}
	}
	checkEnv(ps, field(at, "env"), s.Env)
	for _, k := range sortedKeys(s.Env) {
		if isCredentialVar(k) {
			ps.addf(field(field(at, "env"), k), ErrConflict, "credentials belong in Auth, not in a settings file")
		}
	}
	if s.Permissions != nil {
		s.Permissions.validate(ps, field(at, "permissions"))
	}
	s.Hooks.validate(ps, field(at, "hooks"))
	s.StatusLine.validate(ps, field(at, "statusLine"))
	s.SubagentStatusLine.validate(ps, field(at, "subagentStatusLine"))
	s.Sandbox.validate(ps, field(at, "sandbox"))
	s.AutoMode.validate(ps, field(at, "autoMode"))
	checkNames(ps, field(at, "enabledMcpjsonServers"), s.EnabledMCPJSONServers, "MCP server", mcpNameOK)
	checkNames(ps, field(at, "disabledMcpjsonServers"), s.DisabledMCPJSONServers, "MCP server", mcpNameOK)
	switch s.TUI {
	case "", "default", "fullscreen":
	default:
		ps.addf(field(at, "tui"), ErrInvalid, "value %q, want \"default\" or \"fullscreen\"", s.TUI)
	}
	switch s.Theme {
	case "", "auto", "dark", "light", "dark-daltonized", "light-daltonized", "dark-ansi", "light-ansi":
	default:
		if !strings.HasPrefix(s.Theme, "custom:") || len(s.Theme) == len("custom:") {
			ps.addf(field(at, "theme"), ErrInvalid, "unknown theme %q", s.Theme)
		}
	}
	if s.CleanupPeriodDays != nil && *s.CleanupPeriodDays < 0 {
		ps.addf(field(at, "cleanupPeriodDays"), ErrInvalid, "negative value %d", *s.CleanupPeriodDays)
	}
	checkExtra(ps, at, s.Extra, jsonobj.Keys[Settings](), knownSettingsKey)
}

// checkScope reports keys of s that Claude Code ignores in project or
// local settings (src), at path at.
func (s *Settings) checkScope(ps *problems, at string, src SettingSource) {
	if s == nil {
		return
	}
	const elsewhere = "ignored in %s settings; set it in Session or User.Settings"
	if s.AutoMode != nil {
		ps.addf(field(at, "autoMode"), ErrInvalid, elsewhere, src)
	}
	if p := s.Permissions; p != nil {
		pp := field(at, "permissions")
		if p.DenyInsteadOfPrompting != nil {
			ps.addf(field(pp, "denyInsteadOfPrompting"), ErrInvalid, elsewhere, src)
		}
		if p.DefaultMode == ModeAuto || p.DefaultMode == ModeBypassPermissions {
			ps.addf(field(pp, "defaultMode"), ErrInvalid, "mode %q is "+elsewhere, p.DefaultMode, src)
		}
	}
	if src == SourceProject && s.SkipDangerousModePermissionPrompt != nil {
		ps.addf(field(at, "skipDangerousModePermissionPrompt"), ErrInvalid,
			"ignored in project settings; set it in User.Settings or Project.LocalSettings")
	}
}
