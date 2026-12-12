package headless

import (
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

// Command is the program, arguments, environment and directory that Run,
// Query and Start use, as [Client.Command] returns it, for starting claude
// some other way, such as in a terminal multiplexer. The process must get
// stream-json on standard input, starting with the initialize request.
type Command struct {
	// Path is the program: a name looked up in the target's PATH, or a
	// path.
	Path string
	// Args are the arguments after Path.
	Args []string
	// Env lists NAME=value entries to set. It includes secrets such as
	// WithAPIKey's: never log or display it.
	Env []string
	// Unset names variables to remove from the inherited environment
	// before Env is applied.
	Unset []string
	// Dir is the working directory; empty means the default.
	Dir string
}

// String returns Path and Args, space-separated, without the environment.
// It is meant for logs, not for a shell.
func (c Command) String() string {
	return strings.Join(append([]string{c.Path}, c.Args...), " ")
}

// validate reports option errors and conflicts.
func (c *config) validate() error {
	if len(c.errs) > 0 {
		return c.errs[0]
	}
	if c.permission != nil && c.permissionPromptTool != "" {
		return fmt.Errorf("%w: WithPermissionHandler and WithPermissionPromptTool", ErrInvalidOption)
	}
	for _, u := range c.uploads {
		if u.config && slices.Contains(envNames(c.env), "CLAUDE_CONFIG_DIR") {
			return fmt.Errorf("%w: WithConfigFS and WithConfigDir", ErrInvalidOption)
		}
	}
	if c.continueLast && c.resume != "" {
		return fmt.Errorf("%w: WithContinue and WithResume", ErrInvalidOption)
	}
	return nil
}

// command builds the command line.
func (c *config) command() (Command, error) {
	if err := c.validate(); err != nil {
		return Command{}, err
	}
	a := argv{"-p", "--output-format", "stream-json", "--input-format", "stream-json", "--verbose"}

	// prompt
	if c.systemPrompt != nil {
		a.value("--system-prompt", *c.systemPrompt)
	}
	a.optional("--system-prompt-file", c.systemPromptFile)
	a.optional("--append-system-prompt", c.appendSystemPrompt)
	a.optional("--append-system-prompt-file", c.appendSystemPromptFile)
	a.optional("--append-subagent-system-prompt", c.appendSubagentSystemPrompt)
	a.optional("--append-subagent-system-prompt-file", c.appendSubagentSystemPromptFile)
	a.optional("--system-prompt-snapshot", c.systemPromptSnapshot)
	a.flag("--exclude-dynamic-system-prompt-sections", c.excludeDynamicSections)

	// tools and permissions
	if c.toolsSet {
		a.value("--tools", strings.Join(c.tools, ","))
	}
	a.optional("--allowedTools", strings.Join(c.allowedTools, ","))
	a.optional("--disallowedTools", strings.Join(c.disallowedTools, ","))
	a.optional("--permission-mode", string(c.permissionMode))
	if c.permission != nil {
		a.value("--permission-prompt-tool", "stdio")
	}
	a.optional("--permission-prompt-tool", c.permissionPromptTool)
	a.optional("--permission-prompts", string(c.permissionPrompts))
	a.flag("--restricted", c.restricted)
	a.flag("--disable-slash-commands", c.disableSlashCommands)

	// session
	a.flag("--continue", c.continueLast)
	a.optional("--resume", c.resume)
	a.flag("--fork-session", c.forkSession)
	a.optional("--session-id", c.sessionID)
	a.flag("--no-session-persistence", c.noSessionPersistence)
	a.optional("--name", c.name)
	a.flag("--allow-account-switch", c.allowAccountSwitch)
	a.optional("--resume-session-at", c.resumeSessionAt)
	if c.resumeDropsTurn != nil {
		a.value("--resume-drops-turn", *c.resumeDropsTurn)
	}
	a.flag("--await-initialize", c.awaitInitialize)

	// model
	a.optional("--model", c.model)
	a.optional("--fallback-model", strings.Join(c.fallbackModels, ","))
	a.optional("--effort", string(c.effort))
	a.optional("--betas", strings.Join(c.betas, ","))
	a.optional("--autocompact", c.autocompact)
	a.optional("--thinking", string(c.thinking))
	if c.maxThinkingTokens > 0 {
		a.value("--max-thinking-tokens", strconv.Itoa(c.maxThinkingTokens))
	}
	a.optional("--thinking-display", c.thinkingDisplay)
	if c.taskBudget > 0 {
		a.value("--task-budget", strconv.Itoa(c.taskBudget))
	}

	// configuration
	if c.settings != "" {
		// Two arguments: CLI 2.0.69 and older ignore "--settings=value".
		// A value starting with "-" can only be a path.
		v := c.settings
		if strings.HasPrefix(v, "-") {
			v = "./" + v
		}
		a = append(a, "--settings", v)
	}
	if c.settingSourcesSet {
		sources := make([]string, len(c.settingSources))
		for i, s := range c.settingSources {
			sources[i] = string(s)
		}
		a.value("--setting-sources", strings.Join(sources, ","))
	}
	mcp, err := c.mcpConfigJSON()
	if err != nil {
		return Command{}, err
	}
	for _, v := range append(slices.Clone(c.mcpConfigs), mcp...) {
		a.separate("--mcp-config", v)
	}
	a.flag("--strict-mcp-config", c.strictMCPConfig)
	a.optional("--agent", c.agent)
	for _, d := range c.pluginDirs {
		a.value("--plugin-dir", d)
	}
	for _, u := range c.pluginURLs {
		a.value("--plugin-url", u)
	}
	for _, d := range c.addDirs {
		a.value("--add-dir", d)
	}
	a.flag("--bare", c.bare)
	a.flag("--safe-mode", c.safeMode)

	// output
	if len(c.jsonSchema) > 0 {
		a.value("--json-schema", string(c.jsonSchema))
	}
	a.flag("--include-partial-messages", c.partialMessages)
	a.flag("--include-hook-events", c.hookEvents)
	a.flag("--replay-user-messages", c.replayUserMessages)
	a.flag("--forward-subagent-text", c.forwardSubagentText)
	a.flag("--prompt-suggestions", c.promptSuggestions)

	// limits
	if c.maxTurns > 0 {
		a.value("--max-turns", strconv.Itoa(c.maxTurns))
	}
	if c.maxBudgetUSD > 0 {
		a.value("--max-budget-usd", strconv.FormatFloat(c.maxBudgetUSD, 'f', -1, 64))
	}

	// diagnostics
	if c.debug != nil {
		if *c.debug == "" {
			a = append(a, "--debug")
		} else {
			a.value("--debug", *c.debug)
		}
	}
	a.optional("--debug-file", c.debugFile)
	a.flag("--init", c.init)
	a.flag("--maintenance", c.maintenance)

	a = append(a, c.extraArgs...)
	cmd := Command{
		Path:  c.binary,
		Args:  a,
		Env:   slices.Clone(c.env),
		Unset: slices.Clone(c.unset),
		Dir:   c.dir,
	}
	if err := c.uploadEnv(&cmd); err != nil {
		return Command{}, err
	}
	return cmd, nil
}

// mcpConfigJSON returns the --mcp-config value for WithMCPServers and
// WithSDKMCPServer, or nothing.
func (c *config) mcpConfigJSON() ([]string, error) {
	servers := c.sdkServerConfigs()
	for name, s := range c.mcpServers {
		servers[name] = s
	}
	if len(servers) == 0 {
		return nil, nil
	}
	data, err := json.Marshal(map[string]any{"mcpServers": servers})
	if err != nil {
		return nil, fmt.Errorf("%w: MCP servers: %w", ErrInvalidOption, err)
	}
	return []string{string(data)}, nil
}

// argv collects arguments.
type argv []string

// value adds "--flag=value": the value binds to the flag even when it is
// empty or starts with a dash.
func (a *argv) value(flag, v string) { *a = append(*a, flag+"="+v) }

// optional adds "--flag=value" unless v is empty.
func (a *argv) optional(flag, v string) {
	if v != "" {
		a.value(flag, v)
	}
}

// separate adds "--flag" and v as two arguments, or one "--flag=v" when v
// starts with a dash.
func (a *argv) separate(flag, v string) {
	if strings.HasPrefix(v, "-") {
		a.value(flag, v)
		return
	}
	*a = append(*a, flag, v)
}

// flag adds "--flag" when on.
func (a *argv) flag(flag string, on bool) {
	if on {
		*a = append(*a, flag)
	}
}
