package headless

import (
	"encoding/json"
	"maps"
	"math"
)

// --- prompt ---

// WithSystemPrompt replaces the default system prompt with prompt
// (--system-prompt). An empty prompt is passed as such.
func WithSystemPrompt(prompt string) Option {
	return func(c *config) { c.systemPrompt = &prompt }
}

// WithSystemPromptFile replaces the default system prompt with the
// content of a file on the target (--system-prompt-file).
func WithSystemPromptFile(path string) Option {
	return func(c *config) { c.systemPromptFile = path }
}

// WithAppendSystemPrompt appends text to the system prompt
// (--append-system-prompt).
func WithAppendSystemPrompt(text string) Option {
	return func(c *config) { c.appendSystemPrompt = text }
}

// WithAppendSystemPromptFile appends the content of a file on the target
// to the system prompt (--append-system-prompt-file).
func WithAppendSystemPromptFile(path string) Option {
	return func(c *config) { c.appendSystemPromptFile = path }
}

// WithAppendSubagentSystemPrompt appends text to the system prompt of
// every subagent (--append-subagent-system-prompt).
func WithAppendSubagentSystemPrompt(text string) Option {
	return func(c *config) { c.appendSubagentSystemPrompt = text }
}

// WithAppendSubagentSystemPromptFile appends the content of a file on the
// target to every subagent's system prompt
// (--append-subagent-system-prompt-file).
func WithAppendSubagentSystemPromptFile(path string) Option {
	return func(c *config) { c.appendSubagentSystemPromptFile = path }
}

// WithSystemPromptSnapshot turns recording the system prompt once per
// conversation on or off (--system-prompt-snapshot on|off). Without it the
// CLI decides (on, except under --bare).
func WithSystemPromptSnapshot(on bool) Option {
	return func(c *config) {
		c.systemPromptSnapshot = "off"
		if on {
			c.systemPromptSnapshot = "on"
		}
	}
}

// WithExcludeDynamicSections moves per-machine sections (working
// directory, environment, git status) from the system prompt into the
// first user message, for better prompt-cache reuse
// (--exclude-dynamic-system-prompt-sections).
func WithExcludeDynamicSections() Option {
	return func(c *config) { c.excludeDynamicSections = true }
}

// --- tools and permissions ---

// WithTools sets the built-in tools available (--tools): names such as
// "Bash" and "Read". No names means no built-in tools at all.
func WithTools(names ...string) Option {
	return func(c *config) { c.tools, c.toolsSet = append([]string{}, names...), true }
}

// WithDefaultTools makes the default set of built-in tools available
// (--tools default), undoing an earlier WithTools.
func WithDefaultTools() Option {
	return func(c *config) { c.tools, c.toolsSet = []string{"default"}, true }
}

// WithAllowedTools allows tool calls that match the rules without asking
// (--allowedTools), such as "Read" or "Bash(git log *)". Repeated calls
// add rules.
func WithAllowedTools(rules ...string) Option {
	return func(c *config) { c.allowedTools = append(c.allowedTools, rules...) }
}

// WithDisallowedTools denies tool calls that match the rules
// (--disallowedTools). Repeated calls add rules.
func WithDisallowedTools(rules ...string) Option {
	return func(c *config) { c.disallowedTools = append(c.disallowedTools, rules...) }
}

// WithPermissionMode sets the permission mode (--permission-mode).
func WithPermissionMode(m PermissionMode) Option {
	return func(c *config) { c.permissionMode = m }
}

// WithPermissionPromptTool routes permission prompts to an MCP tool, such
// as "mcp__approver__check" (--permission-prompt-tool). It conflicts with
// WithPermissionHandler.
func WithPermissionPromptTool(tool string) Option {
	return func(c *config) { c.permissionPromptTool = tool }
}

// WithPermissionPrompts says who answers permission prompts
// (--permission-prompts, CLI 2.1.259 or later).
func WithPermissionPrompts(p PermissionPrompts) Option {
	return func(c *config) { c.permissionPrompts = p }
}

// WithRestricted removes the tools that run code and WebFetch unless
// WithTools names them, ignores user, project and local settings, and
// confines file tools to the working directories (--restricted).
func WithRestricted() Option {
	return func(c *config) { c.restricted = true }
}

// WithDisableSlashCommands disables all skills and slash commands
// (--disable-slash-commands).
func WithDisableSlashCommands() Option {
	return func(c *config) { c.disableSlashCommands = true }
}

// --- session ---

// WithResume resumes a conversation (--resume): a session ID, a session
// name or the absolute path of a transcript (.jsonl) on the target. When
// it is a session ID and the CLI starts a different session, the run
// fails with [ErrResumeFailed], unless WithForkSession is set.
func WithResume(session string) Option {
	return func(c *config) { c.resume = session }
}

// WithContinue continues the most recent conversation in the working
// directory (--continue).
func WithContinue() Option {
	return func(c *config) { c.continueLast = true }
}

// WithForkSession makes a resumed conversation continue under a new
// session ID (--fork-session).
func WithForkSession() Option {
	return func(c *config) { c.forkSession = true }
}

// WithSessionID sets the ID of a new session (--session-id). id must be a
// UUID; see [NewSessionID].
func WithSessionID(id string) Option {
	return func(c *config) {
		if !isUUID(id) {
			c.invalid("session ID %q is not a UUID", id)
			return
		}
		c.sessionID = id
	}
}

// WithNoSessionPersistence keeps the session off disk, so it cannot be
// resumed (--no-session-persistence).
func WithNoSessionPersistence() Option {
	return func(c *config) { c.noSessionPersistence = true }
}

// WithName sets the session's display name (--name).
func WithName(name string) Option {
	return func(c *config) { c.name = name }
}

// WithAllowAccountSwitch lets a resumed session continue under another
// account than the one that started it (--allow-account-switch, CLI
// 2.1.341 or later).
func WithAllowAccountSwitch() Option {
	return func(c *config) { c.allowAccountSwitch = true }
}

// --- model ---

// WithModel sets the model: an alias such as "sonnet" or "haiku", or a
// full model name (--model).
func WithModel(model string) Option {
	return func(c *config) { c.model = model }
}

// WithFallbackModels sets the models to fall back to, in order, when the
// main model is overloaded (--fallback-model).
func WithFallbackModels(models ...string) Option {
	return func(c *config) { c.fallbackModels = append([]string{}, models...) }
}

// WithEffort sets the reasoning effort (--effort).
func WithEffort(e Effort) Option {
	return func(c *config) { c.effort = e }
}

// WithBetas adds API beta headers, for API-key users (--betas).
func WithBetas(betas ...string) Option {
	return func(c *config) { c.betas = append(c.betas, betas...) }
}

// WithAutocompact sets the auto-compact window: "auto" or a token count of
// at least 100000 (--autocompact).
func WithAutocompact(window string) Option {
	return func(c *config) { c.autocompact = window }
}

// --- configuration ---

// WithSettings loads more settings from a settings file on the target or
// a JSON string (--settings). Only the last of WithSettings and
// WithSettingsJSON counts.
func WithSettings(fileOrJSON string) Option {
	return func(c *config) { c.settings = fileOrJSON }
}

// WithSettingsJSON is WithSettings with v marshaled to JSON. A value that
// does not marshal is reported as [ErrInvalidOption].
func WithSettingsJSON(v any) Option {
	return func(c *config) {
		data, err := json.Marshal(v)
		if err != nil {
			c.invalid("settings: %v", err)
			return
		}
		c.settings = string(data)
	}
}

// WithSettingSources sets the settings file layers to load
// (--setting-sources). No sources loads none of the user, project and
// local settings files.
//
// It selects settings files only; it does not isolate the run from the
// target's configuration. Plugins installed in the configuration
// directory still load, also together with WithStrictMCPConfig. For a
// run isolated from the target's configuration, give claude a fresh
// configuration directory with [WithConfigFS] or a new [WithConfigDir].
func WithSettingSources(sources ...SettingSource) Option {
	return func(c *config) {
		c.settingSources, c.settingSourcesSet = append([]SettingSource{}, sources...), true
	}
}

// WithMCPConfig loads MCP servers from configuration files on the target
// or JSON strings (--mcp-config, once per value). Repeated calls add
// more.
func WithMCPConfig(fileOrJSON ...string) Option {
	return func(c *config) { c.mcpConfigs = append(c.mcpConfigs, fileOrJSON...) }
}

// WithMCPServers adds MCP servers by name, passed as one JSON
// configuration (--mcp-config) together with WithSDKMCPServer servers.
func WithMCPServers(servers map[string]MCPServer) Option {
	return func(c *config) {
		if c.mcpServers == nil {
			c.mcpServers = map[string]MCPServer{}
		}
		maps.Copy(c.mcpServers, servers)
	}
}

// WithStrictMCPConfig uses only the MCP servers given by options, ignoring
// every other MCP configuration (--strict-mcp-config).
func WithStrictMCPConfig() Option {
	return func(c *config) { c.strictMCPConfig = true }
}

// WithAgents defines subagents by name. They travel in the initialize
// request rather than on the command line, so [Client.Command] does not
// show them.
func WithAgents(agents map[string]Agent) Option {
	return func(c *config) {
		if c.agents == nil {
			c.agents = map[string]Agent{}
		}
		maps.Copy(c.agents, agents)
	}
}

// WithAgent runs the session as the named agent (--agent).
func WithAgent(name string) Option {
	return func(c *config) { c.agent = name }
}

// WithPluginDir loads a plugin from a directory or .zip on the target
// (--plugin-dir). Repeated calls add more.
func WithPluginDir(paths ...string) Option {
	return func(c *config) { c.pluginDirs = append(c.pluginDirs, paths...) }
}

// WithPluginURL fetches a plugin .zip from a URL (--plugin-url). Repeated
// calls add more.
func WithPluginURL(urls ...string) Option {
	return func(c *config) { c.pluginURLs = append(c.pluginURLs, urls...) }
}

// WithAddDir gives tools access to more directories on the target
// (--add-dir). Repeated calls add more.
func WithAddDir(dirs ...string) Option {
	return func(c *config) { c.addDirs = append(c.addDirs, dirs...) }
}

// WithBare runs in minimal mode: no settings hooks, LSP, plugin sync,
// auto-memory or CLAUDE.md discovery, and only API-key authentication
// (--bare).
//
// --bare reads credentials only from ANTHROPIC_API_KEY or an apiKeyHelper
// setting. It never uses a subscription login (OAuth or the keychain), so a
// session that runs on a subscription cannot use WithBare.
//
// Without --bare the CLI adds a system reminder to the conversation with the
// account email, the working directory and the date. No other option
// removes it (checked with CLI 2.1.346); keep that in mind when a session
// must not tell the model who the account belongs to.
func WithBare() Option {
	return func(c *config) { c.bare = true }
}

// WithSafeMode starts with all customizations disabled, for
// troubleshooting (--safe-mode).
func WithSafeMode() Option {
	return func(c *config) { c.safeMode = true }
}

// --- output ---

// WithJSONSchema makes the final answer conform to a JSON Schema; the
// result carries it in StructuredOutput (--json-schema).
func WithJSONSchema(schema json.RawMessage) Option {
	return func(c *config) {
		if !json.Valid(schema) {
			c.invalid("JSON schema is not valid JSON")
			return
		}
		c.jsonSchema = schema
	}
}

// WithPartialMessages streams partial messages as [*StreamEvent]s
// (--include-partial-messages).
func WithPartialMessages() Option {
	return func(c *config) { c.partialMessages = true }
}

// WithHookEvents streams hook lifecycle messages as [*HookLifecycle]
// (--include-hook-events).
func WithHookEvents() Option {
	return func(c *config) { c.hookEvents = true }
}

// WithReplayUserMessages echoes the prompts sent on standard input back
// as [*UserMessage]s with IsReplay set (--replay-user-messages).
func WithReplayUserMessages() Option {
	return func(c *config) { c.replayUserMessages = true }
}

// WithForwardSubagentText forwards subagents' text and thinking as
// messages with ParentToolUseID set (--forward-subagent-text).
func WithForwardSubagentText() Option {
	return func(c *config) { c.forwardSubagentText = true }
}

// WithPromptSuggestions sends a [*PromptSuggestion] after each turn
// (--prompt-suggestions).
func WithPromptSuggestions() Option {
	return func(c *config) { c.promptSuggestions = true }
}

// --- limits ---

// WithMaxTurns ends a run after n agentic turns with an
// error_max_turns result (--max-turns). n < 1 is invalid.
func WithMaxTurns(n int) Option {
	return func(c *config) {
		if n < 1 {
			c.invalid("max turns %d", n)
			return
		}
		c.maxTurns = n
	}
}

// WithMaxBudgetUSD ends a run once it has cost usd dollars, with an
// error_max_budget_usd result (--max-budget-usd). usd must be positive.
func WithMaxBudgetUSD(usd float64) Option {
	return func(c *config) {
		if !(usd > 0) || math.IsInf(usd, 0) {
			c.invalid("max budget %v", usd)
			return
		}
		c.maxBudgetUSD = usd
	}
}

// --- diagnostics ---

// WithDebug turns on debug output, optionally only for categories such
// as "hooks,mcp" or "!hooks" (--debug[=filter]). Debug output goes to
// standard error unless WithDebugFile is set.
func WithDebug(filter string) Option {
	return func(c *config) { c.debug = &filter }
}

// WithDebugFile writes debug logs to a file on the target (--debug-file).
func WithDebugFile(path string) Option {
	return func(c *config) { c.debugFile = path }
}

// WithInit runs the Setup hooks with the "init" trigger before the
// session (--init).
func WithInit() Option {
	return func(c *config) { c.init = true }
}

// WithMaintenance runs the Setup hooks with the "maintenance" trigger
// before the session (--maintenance).
func WithMaintenance() Option {
	return func(c *config) { c.maintenance = true }
}
