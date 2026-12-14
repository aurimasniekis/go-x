package headless

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/claude/settings"
	"github.com/aurimasniekis/go-x/hostexec"
)

// Option configures a [Client] (as a default for every call, given to
// [New]) or one call (given to Run, Query, Start or Command, after the
// Client's). When two options set the same thing, the later one wins;
// options that add to a list (WithAllowedTools, WithAddDir, WithEnv, ...)
// accumulate.
//
// Each option's doc comment names the CLI flag or environment variable it
// sets. Options marked "Experimental:" use flags or control requests that
// the official SDKs send but the CLI does not document; they may change
// or disappear in any CLI release.
type Option func(*config)

// Defaults of the process options.
const (
	// DefaultBinary is the program run when WithBinary is not given,
	// looked up in the target's PATH.
	DefaultBinary = "claude"
	// DefaultMaxLineSize is the longest line of output accepted when
	// WithMaxLineSize is not given.
	DefaultMaxLineSize = 16 << 20
	// DefaultShutdownGrace is how long each shutdown step waits when
	// WithShutdownGrace is not given.
	DefaultShutdownGrace = 5 * time.Second
)

// config is the resolved set of options of one call.
type config struct {
	// process
	host        *hostexec.Host
	binary      string
	dir         string
	env         []string // WithEnv values, without the defaults; see environ
	unset       []string
	logger      *slog.Logger
	clock       func() time.Time
	stderr      func(string)
	maxLine     int
	grace       time.Duration
	msgBuffer   int
	noInterrupt bool
	minVersion  Version
	extraArgs   []string
	errs        []error
	start       startFunc // tests only; nil means hostexec

	// prompt
	systemPrompt                   *string
	systemPromptFile               string
	appendSystemPrompt             string
	appendSystemPromptFile         string
	appendSubagentSystemPrompt     string
	appendSubagentSystemPromptFile string
	systemPromptSnapshot           string
	excludeDynamicSections         bool

	// tools and permissions
	tools                []string
	toolsSet             bool
	allowedTools         []string
	disallowedTools      []string
	permissionMode       PermissionMode
	permissionPromptTool string
	permissionPrompts    PermissionPrompts
	restricted           bool
	disableSlashCommands bool

	// session
	continueLast         bool
	resume               string
	forkSession          bool
	sessionID            string
	noSessionPersistence bool
	name                 string
	allowAccountSwitch   bool
	resumeSessionAt      string
	resumeDropsTurn      *string
	awaitInitialize      bool

	// model
	model             string
	fallbackModels    []string
	effort            Effort
	betas             []string
	autocompact       string
	thinking          Thinking
	maxThinkingTokens int
	thinkingDisplay   string
	taskBudget        int

	// config
	settings          string
	settingSources    []SettingSource
	settingSourcesSet bool
	mcpConfigs        []string
	mcpServers        map[string]MCPServer
	strictMCPConfig   bool
	agents            map[string]Agent
	agent             string
	pluginDirs        []string
	pluginURLs        []string
	addDirs           []string
	bare              bool
	safeMode          bool

	// output
	jsonSchema          json.RawMessage
	partialMessages     bool
	hookEvents          bool
	replayUserMessages  bool
	forwardSubagentText bool
	promptSuggestions   bool

	// limits
	maxTurns     int
	maxBudgetUSD float64

	// diagnostics
	debug       *string
	debugFile   string
	init        bool
	maintenance bool

	// callbacks
	permission PermissionFunc
	hooks      []hookRegistration
	sdkServers map[string]MCPHandler

	uploads []upload
}

// newConfig applies opts to the defaults.
func newConfig(opts ...[]Option) *config {
	cfg := &config{
		binary:  DefaultBinary,
		maxLine: DefaultMaxLineSize,
		grace:   DefaultShutdownGrace,
		unset:   []string{"CLAUDECODE"},
	}
	for _, list := range opts {
		for _, opt := range list {
			if opt != nil {
				opt(cfg)
			}
		}
	}
	return cfg
}

// invalid records an option error, reported before anything starts.
func (c *config) invalid(format string, args ...any) {
	c.errs = append(c.errs, fmt.Errorf("%w: %s", ErrInvalidOption, fmt.Sprintf(format, args...)))
}

// autoUpdaterEnv is set to 1 by default, so that claude does not update
// itself while this package drives it.
const autoUpdaterEnv = "DISABLE_AUTOUPDATER"

// environ returns the variables to set: the default DISABLE_AUTOUPDATER=1
// unless WithoutEnv named it or WithEnv set it, followed by the WithEnv
// values. The unset names apply before all of them, so a WithEnv value
// always reaches claude, whatever the option order.
func (c *config) environ() []string {
	env := make([]string, 0, len(c.env)+1)
	if !slices.Contains(c.unset, autoUpdaterEnv) && !slices.Contains(envNames(c.env), autoUpdaterEnv) {
		env = append(env, autoUpdaterEnv+"=1")
	}
	return append(env, c.env...)
}

// setEnv adds or replaces NAME=value.
func (c *config) setEnv(name, value string) {
	if name == "" || strings.ContainsAny(name, "=\x00") {
		c.invalid("environment variable name %q", name)
		return
	}
	c.env = slices.DeleteFunc(c.env, func(kv string) bool {
		k, _, _ := strings.Cut(kv, "=")
		return k == name
	})
	c.env = append(c.env, name+"="+value)
}

// hasCallbacks reports whether the CLI may send requests that need an
// answer: permission prompts, hooks or SDK MCP servers.
func (c *config) hasCallbacks() bool {
	return c.permission != nil || len(c.hooks) > 0 || len(c.sdkServers) > 0
}

// --- process options ---

// WithHost runs claude on h: this machine (the default, also for a nil
// h), an SSH host or a container. Uploads from WithConfigFS and WithFiles
// go to h too.
func WithHost(h *hostexec.Host) Option {
	return func(c *config) { c.host = h }
}

// WithBinary sets the claude program: a name looked up in the target's
// PATH, or a path. The default is [DefaultBinary].
func WithBinary(path string) Option {
	return func(c *config) {
		if path == "" {
			c.invalid("empty binary")
			return
		}
		c.binary = path
	}
}

// WithDir sets the working directory, an absolute path on the target.
// The default is the Host's default (this process's directory locally).
func WithDir(dir string) Option {
	return func(c *config) { c.dir = dir }
}

// WithEnv sets the environment variable name to value for claude, on top
// of the environment it inherits on the target. Values never appear on a
// command line or in logs, so this is the place for secrets. Repeated
// calls add variables; a later value for the same name wins. A WithEnv
// value always applies, before or after a WithoutEnv naming the same
// variable: WithoutEnv only removes inherited variables.
//
// By default DISABLE_AUTOUPDATER=1 is set and CLAUDECODE is removed, so
// that a claude started from inside Claude Code does not think it is
// nested. WithEnv("CLAUDECODE", ...) and WithoutEnv("DISABLE_AUTOUPDATER")
// undo either.
func WithEnv(name, value string) Option {
	return func(c *config) { c.setEnv(name, value) }
}

// WithoutEnv removes the named variables from the environment claude
// inherits on the target, and drops the default DISABLE_AUTOUPDATER=1
// when named. It never removes a value set with [WithEnv], [WithAPIKey],
// [WithOAuthToken] or [WithConfigDir], whatever the option order: the
// names are removed first and the set values applied after them, like
// claude/settings' Launch.Environ. So WithoutEnv(launch.Unset...) and
// WithEnv calls for launch.SecretEnv may come in any order.
func WithoutEnv(names ...string) Option {
	return func(c *config) { c.unset = append(c.unset, names...) }
}

// WithAPIKey authenticates with an Anthropic API key
// (ANTHROPIC_API_KEY). Like every WithEnv value it never appears on a
// command line.
func WithAPIKey(key string) Option {
	return WithEnv("ANTHROPIC_API_KEY", key)
}

// WithOAuthToken authenticates with a long-lived OAuth token from
// "claude setup-token" (CLAUDE_CODE_OAUTH_TOKEN).
func WithOAuthToken(token string) Option {
	return WithEnv("CLAUDE_CODE_OAUTH_TOKEN", token)
}

// WithConfigDir points claude at a configuration directory on the target
// (CLAUDE_CONFIG_DIR) instead of ~/.claude. Sessions are stored there, so
// resuming needs the same directory.
func WithConfigDir(path string) Option {
	return WithEnv("CLAUDE_CONFIG_DIR", path)
}

// WithLaunch applies a claude/settings Launch, as Profile.Render returns
// it, so a profile's flags and environment need no hand-written glue:
//
//   - l.Args are appended like [WithArgs], after every flag this package
//     builds, so the values of --mcp-config and --add-dir cannot swallow
//     them. They come after the arguments of earlier WithArgs calls.
//   - l.Env and l.SecretEnv are set like [WithEnv] (SecretEnv wins over
//     Env for the same name). Values never appear on a command line or
//     in logs; names are applied in sorted order.
//   - l.Unset is removed like [WithoutEnv]: from the inherited
//     environment only, so it never removes a value set by WithLaunch,
//     [WithEnv], [WithAPIKey] or [WithOAuthToken].
//
// It composes with [WithSDKMCPServer], [WithMCPConfig] and
// [WithStrictMCPConfig]: every --mcp-config value is passed (the
// Launch's after this package's own) and --strict-mcp-config applies to
// all of them. Flags that both the Launch and an option produce reach
// claude twice, so set each in one place; see the settings profile
// guide.
//
// A Launch normally sets CLAUDE_CONFIG_DIR. When WithLaunch and
// [WithConfigDir] (or WithEnv) both set it, the one applied later wins,
// like any two WithEnv calls. [WithConfigFS] sets the variable itself
// and rejects any other value with [ErrInvalidOption]: remove
// CLAUDE_CONFIG_DIR from a copy of Launch.Env first. An invalid
// variable name in Env or SecretEnv is reported as [ErrInvalidOption]
// before anything starts.
func WithLaunch(l settings.Launch) Option {
	return func(c *config) {
		c.unset = append(c.unset, l.Unset...)
		for _, env := range []map[string]string{l.Env, l.SecretEnv} {
			for _, name := range slices.Sorted(maps.Keys(env)) {
				c.setEnv(name, env[name])
			}
		}
		c.extraArgs = append(c.extraArgs, l.Args...)
	}
}

// WithLogger sets a logger for debug records: the command line (never
// environment values), skipped output lines and control requests. A nil
// logger, the default, keeps the package silent.
func WithLogger(l *slog.Logger) Option {
	return func(c *config) { c.logger = l }
}

// WithClock sets the source of "now" that [Session.ReadTurn] uses for its
// timings. The default is time.Now. Tests pass a fake to get exact
// durations.
func WithClock(now func() time.Time) Option {
	return func(c *config) { c.clock = now }
}

// WithStderr calls fn with each line claude writes to standard error, as
// it arrives. fn runs on the goroutine that copies standard error, so it
// must return quickly. The last 8 KiB of standard error are kept for
// [ExitError] either way.
func WithStderr(fn func(line string)) Option {
	return func(c *config) { c.stderr = fn }
}

// WithMaxLineSize sets the longest line of output accepted, in bytes. A
// longer line ends the session with [ErrLineTooLong]. The default is
// [DefaultMaxLineSize]; n < 1 is invalid.
func WithMaxLineSize(n int) Option {
	return func(c *config) {
		if n < 1 {
			c.invalid("max line size %d", n)
			return
		}
		c.maxLine = n
	}
}

// WithShutdownGrace sets how long each step of a shutdown waits: for the
// interrupt to be answered, for claude to exit after its input is closed,
// and after SIGTERM before SIGKILL. It also bounds how long output may
// stay open after claude exits (a child holding it). The default is
// [DefaultShutdownGrace]; d <= 0 is invalid.
func WithShutdownGrace(d time.Duration) Option {
	return func(c *config) {
		if d <= 0 {
			c.invalid("shutdown grace %v", d)
			return
		}
		c.grace = d
	}
}

// WithMessageBuffer caps how many messages may wait to be read. Without
// it the queue is unbounded, so a control request never deadlocks behind
// unread messages, but memory grows while nobody reads. Over the cap the
// session ends with [ErrSlowConsumer]. n < 1 is invalid.
func WithMessageBuffer(n int) Option {
	return func(c *config) {
		if n < 1 {
			c.invalid("message buffer %d", n)
			return
		}
		c.msgBuffer = n
	}
}

// WithNoInterrupt makes cancellation skip the interrupt request: claude
// gets SIGTERM after its input is closed and the grace period passes, and
// the open turn produces no result.
func WithNoInterrupt() Option {
	return func(c *config) { c.noInterrupt = true }
}

// WithMinVersion makes Run, Query and Start check the CLI version first
// ("claude --version", once per Client, host and binary) and fail with a
// [*VersionError] when it is older than v. Without it, no version check
// runs.
func WithMinVersion(v Version) Option {
	return func(c *config) { c.minVersion = v }
}

// WithArgs appends arguments verbatim, after every flag this package
// builds: an escape hatch for flags without an option.
func WithArgs(args ...string) Option {
	return func(c *config) { c.extraArgs = append(c.extraArgs, args...) }
}
