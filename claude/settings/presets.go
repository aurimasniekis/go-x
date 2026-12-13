package settings

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/aurimasniekis/go-x/claude/settings/internal/jsonobj"
)

// UnattendedOption changes what [Unattended] returns.
type UnattendedOption func(*unattendedOptions)

// unattendedOptions holds the UnattendedOption settings.
type unattendedOptions struct {
	userSettings        bool
	denyTerminalPrompts bool
	allowedPrompts      []string
	codeMode            bool
}

// CodeModeEnv is the environment variable that turns on Claude Code's
// experimental Code Mode.
const CodeModeEnv = "CLAUDE_CODE_EXPERIMENTAL_CODE_MODE"

// DenyTerminalPrompts denies the tools that ask a person a question at
// the terminal, AskUserQuestion and EnterPlanMode, which would wait
// forever in a session nobody watches. permissions.denyInsteadOfPrompting in
// [Unattended] covers permission prompts only. The rules go to the same
// place as the other unattended settings.
//
// Deny rules win in Claude Code, so a profile merged over the result
// cannot re-enable a denied tool. A session that must keep one of the
// tools lists it in allowed (for example "EnterPlanMode"): that tool is
// then not denied.
func DenyTerminalPrompts(allowed ...string) UnattendedOption {
	return func(o *unattendedOptions) {
		o.denyTerminalPrompts = true
		o.allowedPrompts = append(o.allowedPrompts, allowed...)
	}
}

// CodeMode prepares the session for Claude Code's experimental Code
// Mode: it sets [CodeModeEnv]=1 in the profile environment and records
// both Code Mode caveats as accepted in the state, so the session does
// not stop at the opt-in dialog. A profile that sets [CodeModeEnv]
// itself (in Env or in the env of its user or session settings) gets
// the same state at [Profile.Render] without this option, unless it
// already answers the caveats.
func CodeMode() UnattendedOption {
	return func(o *unattendedOptions) { o.codeMode = true }
}

// InUserSettings puts the unattended settings in the user settings.json
// (owned keys, persistent across launches) instead of the --settings
// session file.
func InUserSettings() UnattendedOption {
	return func(o *unattendedOptions) { o.userSettings = true }
}

// Unattended returns a Profile for a session nobody watches:
//
//   - permissions.denyInsteadOfPrompting: tool calls that would wait on a
//     permission prompt are denied instead (Claude Code 2.1.319 and
//     later);
//   - tui "default": the classic renderer, which keeps the terminal's
//     scrollback readable by a viewer;
//   - [UnattendedState] for the trusted directories (real absolute paths
//     on the target), so first-run, theme and trust dialogs are skipped;
//   - DISABLE_AUTOUPDATER=1 and DISABLE_UPDATES=1 in the environment, so
//     the version stays the one installed.
//
// [DenyTerminalPrompts] and [CodeMode] add to it.
//
// The settings go to the --settings session file by default, which
// Claude Code reads but never writes; [InUserSettings] puts them in the
// user settings.json instead. Layer your own profile over the result
// with [MergeProfiles].
func Unattended(trusted []string, opts ...UnattendedOption) Profile {
	var o unattendedOptions
	for _, opt := range opts {
		opt(&o)
	}
	s := &Settings{
		Permissions: &Permissions{DenyInsteadOfPrompting: new(true)},
		TUI:         "default",
	}
	p := Profile{
		State: UnattendedState(trusted...),
		Env:   map[string]string{"DISABLE_AUTOUPDATER": "1", "DISABLE_UPDATES": "1"},
	}
	if o.denyTerminalPrompts {
		for _, tool := range []string{"AskUserQuestion", "EnterPlanMode"} {
			if !slices.Contains(o.allowedPrompts, tool) {
				s.Permissions.Deny = append(s.Permissions.Deny, NewPermissionRule(tool, ""))
			}
		}
	}
	if o.codeMode {
		p.Env[CodeModeEnv] = "1"
		p.State.CodeModeCaveatsAccepted = new(true)
		p.State.CodeModeAutoModeCaveatAccepted = new(true)
	}
	if o.userSettings {
		p.User.Settings = s
	} else {
		p.Session = s
	}
	return p
}

// ProtectRules returns deny rules that stop Claude's file tools from
// editing the files that configure its next launch: launch/,
// settings.json and .claude.json in the config directory and, when
// Layout.WorkDir is set, .claude/settings.json,
// .claude/settings.local.json and .claude/launch/ in the project. Add
// them to the session or user Permissions.Deny of a profile whose
// sessions may edit files. The rules cover the Edit and Write tools;
// shell commands are not covered, and neither are the config
// directory's CLAUDE.md, agents/, skills/, commands/, rules/ and
// output-styles/ (agent and skill frontmatter can carry hooks).
//
// It returns an error wrapping [ErrLayout] for a bad Layout, and
// [ErrPath] when a directory holds a glob character ("*?[]{}\!"), which
// a rule cannot match literally.
func ProtectRules(l Layout) ([]PermissionRule, error) {
	if !validAbsPath(l.ConfigDir) || l.WorkDir != "" && !validAbsPath(l.WorkDir) {
		return nil, fmt.Errorf("%w: directories must be clean absolute paths", ErrLayout)
	}
	var targets []string
	add := func(dir string, rel ...string) error {
		if strings.ContainsAny(dir, "*?[]{}\\!") {
			return fmt.Errorf("%w: %q holds a glob character", ErrPath, dir)
		}
		for _, r := range rel {
			targets = append(targets, "/"+joinDir(dir, r))
		}
		return nil
	}
	if err := add(l.ConfigDir, "launch/**", "settings.json", ".claude.json"); err != nil {
		return nil, err
	}
	if l.WorkDir != "" {
		if err := add(l.WorkDir, ".claude/settings.json", ".claude/settings.local.json", ".claude/launch/**"); err != nil {
			return nil, err
		}
	}
	var rules []PermissionRule
	for _, tool := range []string{"Edit", "Write"} {
		for _, t := range targets {
			rules = append(rules, NewPermissionRule(tool, t))
		}
	}
	return rules, nil
}

// joinDir joins an absolute directory and a relative path.
func joinDir(dir, rel string) string {
	if dir == "/" {
		return "/" + rel
	}
	return dir + "/" + rel
}

// CommandKeys returns the top-level settings keys (path.Match patterns)
// that run commands, add credentials or environment, change what hooks,
// plugins, the sandbox or the auto mode classifier allow, or reroute
// Claude Code. Pass them to [StripKeys] so that only the profile can set
// them in a settings.json that a session could edit between launches.
// The slice is new on every call.
func CommandKeys() []string {
	return []string{
		"disableAllHooks", "hooks", "env", "*Helper", "*Helpers", "awsAuthRefresh", "awsCredentialExport",
		"gcpAuthRefresh", "processWrapper", "statusLine", "subagentStatusLine", "fileSuggestion",
		"sshHostCommands", "permissions", "autoMode", "sandbox", "enabledPlugins", "extraKnownMarketplaces",
		"pluginConfigs", "enableAllProjectMcpServers", "enabledMcpjsonServers", "allowedHttpHookUrls",
		"httpHookAllowedEnvVars", "autoMemoryDirectory",
	}
}

// MergeProfiles layers overlays over base, in order, and returns the
// result. Settings merge with [MergeSettings]; MCP servers, agents,
// skills, commands, output styles, rules and files are replaced whole
// by name or path; ClaudeMD and SystemPrompt are joined with a blank
// line; AddDirs and PluginDirs are concatenated without duplicates;
// boolean flags are set if any profile sets them; a non-nil
// SettingSources and a non-zero Auth replace earlier ones; Env and
// SecretEnv merge per key; State merges like JSON objects.
//
// The inputs are not modified. The result shares no memory with them,
// except values inside Agent, Skill and Command Frontmatter maps.
func MergeProfiles(base Profile, overlays ...Profile) Profile {
	var out Profile
	all := append([]Profile{base}, overlays...)
	for i := range all {
		p := &all[i]
		mergeScope(&out.User, &p.User)
		if p.Project != nil {
			if out.Project == nil {
				out.Project = &ProjectScope{}
			}
			mergeScope(&out.Project.Scope, &p.Project.Scope)
			if p.Project.LocalSettings != nil {
				out.Project.LocalSettings = MergeSettings(out.Project.LocalSettings, p.Project.LocalSettings)
			}
			if p.Project.MCP != nil {
				if out.Project.MCP == nil {
					out.Project.MCP = &MCPConfig{}
				}
				mergeMCP(out.Project.MCP, p.Project.MCP)
			}
		}
		if p.Session != nil {
			out.Session = MergeSettings(out.Session, p.Session)
		}
		mergeMCP(&out.MCP, &p.MCP)
		out.StrictMCP = out.StrictMCP || p.StrictMCP
		if p.SettingSources != nil {
			out.SettingSources = slices.Clone(p.SettingSources)
		}
		out.NoFileSettings = out.NoFileSettings || p.NoFileSettings
		out.SystemPrompt = joinText(out.SystemPrompt, p.SystemPrompt)
		out.ReplaceSystemPrompt = out.ReplaceSystemPrompt || p.ReplaceSystemPrompt
		out.AddDirs = appendUnique(out.AddDirs, p.AddDirs)
		out.PluginDirs = appendUnique(out.PluginDirs, p.PluginDirs)
		mergeState(&out.State, &p.State)
		if !p.Auth.empty() {
			out.Auth = p.Auth
		}
		out.Env = mergeMap(out.Env, p.Env)
		out.SecretEnv = mergeMap(out.SecretEnv, p.SecretEnv)
	}
	return out
}

// mergeScope merges src into dst.
func mergeScope(dst, src *Scope) {
	if src.Settings != nil {
		dst.Settings = MergeSettings(dst.Settings, src.Settings)
	}
	dst.ClaudeMD = joinText(dst.ClaudeMD, src.ClaudeMD)
	dst.Rules = replaceByName(dst.Rules, src.Rules, func(r *RuleFile) string { return r.Name }, cloneRule)
	dst.Agents = replaceByName(dst.Agents, src.Agents, func(a *Agent) string { return a.Name }, cloneAgent)
	dst.Commands = replaceByName(dst.Commands, src.Commands, func(c *Command) string { return c.Name }, cloneCommand)
	dst.Skills = replaceByName(dst.Skills, src.Skills, func(s *Skill) string { return s.Name }, cloneSkill)
	dst.OutputStyles = replaceByName(dst.OutputStyles, src.OutputStyles, func(o *OutputStyle) string { return o.Name },
		func(o *OutputStyle) OutputStyle { return *o })
	for _, p := range sortedKeys(src.Files) {
		if dst.Files == nil {
			dst.Files = map[string]File{}
		}
		f := src.Files[p]
		f.Data = slices.Clone(f.Data)
		dst.Files[p] = f
	}
}

// mergeMCP merges src's servers into dst, replacing same-named ones.
func mergeMCP(dst, src *MCPConfig) {
	c := src.clone()
	for _, name := range sortedKeys(c.Servers) {
		if dst.Servers == nil {
			dst.Servers = map[string]MCPServer{}
		}
		dst.Servers[name] = c.Servers[name]
	}
	dst.Extra = jsonobj.MergeMaps(dst.Extra, c.Extra)
}

// replaceByName returns dst with each element of src replacing the
// element of the same name in place, or appended.
func replaceByName[T any](dst, src []T, name func(*T) string, clone func(*T) T) []T {
	for i := range src {
		c := clone(&src[i])
		n := name(&src[i])
		if j := slices.IndexFunc(dst, func(x T) bool { return name(&x) == n }); j >= 0 {
			dst[j] = c
			continue
		}
		dst = append(dst, c)
	}
	return dst
}

// joinText joins two texts with a blank line, skipping empty ones.
func joinText(a, b string) string {
	switch {
	case a == "":
		return b
	case b == "":
		return a
	}
	return strings.TrimRight(a, "\n") + "\n\n" + b
}

func cloneRule(r *RuleFile) RuleFile {
	c := *r
	c.Paths = slices.Clone(r.Paths)
	return c
}

func cloneAgent(a *Agent) Agent {
	c := *a
	c.Tools = slices.Clone(a.Tools)
	c.DisallowedTools = slices.Clone(a.DisallowedTools)
	c.Skills = slices.Clone(a.Skills)
	c.MCPServers = make([]json.RawMessage, 0, len(a.MCPServers))
	for _, s := range a.MCPServers {
		c.MCPServers = append(c.MCPServers, slices.Clone(s))
	}
	if a.MCPServers == nil {
		c.MCPServers = nil
	}
	c.Hooks = mergeHooks(nil, a.Hooks)
	c.Frontmatter = maps.Clone(a.Frontmatter)
	return c
}

func cloneCommand(cm *Command) Command {
	c := *cm
	c.AllowedTools = slices.Clone(cm.AllowedTools)
	c.Frontmatter = maps.Clone(cm.Frontmatter)
	return c
}

func cloneSkill(s *Skill) Skill {
	c := *s
	c.AllowedTools = slices.Clone(s.AllowedTools)
	c.Paths = slices.Clone(s.Paths)
	if s.UserInvocable != nil {
		c.UserInvocable = new(*s.UserInvocable)
	}
	c.Hooks = mergeHooks(nil, s.Hooks)
	c.Frontmatter = maps.Clone(s.Frontmatter)
	if s.Files != nil {
		c.Files = make(map[string]File, len(s.Files))
		for k, v := range s.Files {
			v.Data = slices.Clone(v.Data)
			c.Files[k] = v
		}
	}
	return c
}
