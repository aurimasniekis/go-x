package settings

import (
	"fmt"
	"regexp"
)

// Profile describes one Codex CLI launch. The zero Profile is valid: it
// renders the launch flags every launch gets and nothing else. A Profile
// is plain data; it is safe to share between goroutines as long as
// nobody modifies it.
type Profile struct {
	// Model is passed as -m. Empty leaves Codex's default.
	Model string
	// Provider selects the model provider by ID (-c model_provider=...):
	// a built-in one such as "openai" or one of Providers. Empty leaves
	// Codex's default.
	Provider string
	// Providers defines custom model providers, keyed by provider ID
	// (letters, digits, "_" and "-"), as model_providers.<id> overrides.
	Providers map[string]ModelProvider
	// MCPServers are the MCP servers, keyed by server name (letters,
	// digits, "_" and "-"), as mcp_servers.<name> overrides.
	MCPServers map[string]MCPServer
	// Skills are written to skills/<name>/SKILL.md in CODEX_HOME.
	Skills []Skill
	// Auth is the credential written to auth.json.
	Auth Auth
	// Sandbox is passed as -s: "read-only", "workspace-write" or
	// "danger-full-access". Empty leaves Codex's default.
	Sandbox string
	// Approval is passed as -a: "untrusted", "on-failure", "on-request" or
	// "never". Empty leaves Codex's default.
	Approval string
	// AddDirs are extra writable directories, passed as --add-dir.
	AddDirs []string
	// SecretEnv holds credentials Codex reads from its environment, for
	// example the variable named by a provider's EnvKey. They go to
	// [Launch.SecretEnv], never to the command line or a file.
	SecretEnv map[string]string
	// Extra holds further "-c" overrides: dotted key to value, such as
	// "tui.notifications": true. Values may be strings, booleans, numbers,
	// slices and maps of those. Fields above win over Extra for the keys
	// they set. Extra values appear on the command line: never put
	// secrets in them.
	Extra map[string]any
}

// ModelProvider is a custom model provider, the model_providers.<id>
// table of Codex's config.
type ModelProvider struct {
	// Name is the display name. Required.
	Name string
	// BaseURL is the API base URL. Required.
	BaseURL string
	// EnvKey names the environment variable that holds the API key; put
	// the value in [Profile.SecretEnv].
	EnvKey string
	// WireAPI is "responses" or "chat". Empty leaves Codex's default.
	WireAPI string
	// QueryParams are appended to every request URL.
	QueryParams map[string]string
	// Headers are static request headers. They appear on the command
	// line: never put secrets in them.
	Headers map[string]string
	// EnvHeaders maps a header name to the environment variable that
	// holds its value.
	EnvHeaders map[string]string
}

// MCPServer is one MCP server, the mcp_servers.<name> table of Codex's
// config. Exactly one of Command and URL is set.
type MCPServer struct {
	// Command starts a stdio server, with Args.
	Command string
	// Args are the arguments of Command.
	Args []string
	// Env sets variables for a stdio server. The values appear on the
	// command line: never put secrets in them; use EnvVars.
	Env map[string]string
	// EnvVars names variables of Codex's own environment that a stdio
	// server inherits (env_vars), which is how a secret reaches it.
	EnvVars []string
	// URL is the endpoint of a streamable HTTP server.
	URL string
	// BearerTokenEnv names the variable holding the bearer token of a URL
	// server (bearer_token_env_var).
	BearerTokenEnv string
	// StartupTimeoutSec and ToolTimeoutSec are the timeouts in seconds;
	// zero leaves Codex's defaults.
	StartupTimeoutSec, ToolTimeoutSec int
	// Disabled keeps the server configured but off (enabled = false).
	Disabled bool
}

// Skill is a Codex skill: a directory with a SKILL.md and optional
// resources.
type Skill struct {
	// Name is the directory name and the skill's name: letters, digits,
	// "_", "-" and ".", not starting with ".". Required.
	Name string
	// Description tells Codex when to use the skill. Required.
	Description string
	// Body is the Markdown of SKILL.md below the front matter.
	Body string
	// Files are further files of the skill directory, by slash path
	// relative to it (scripts/run.sh). They are written with mode 0644,
	// or 0755 for names that Executable lists.
	Files map[string][]byte
	// Executable lists the keys of Files that are written with mode 0755.
	Executable []string
}

// Auth is the credential Codex runs with.
type Auth struct {
	// APIKey is written to auth.json in API-key mode, as "codex login
	// --with-api-key" does, with mode 0600. Codex ignores OPENAI_API_KEY
	// from its environment in interactive mode, so a file is the only way.
	APIKey string
	// Clear removes auth.json and auth.lock, for runs that authenticate
	// through a provider's EnvKey only. Exclusive with APIKey.
	Clear bool
}

var nameRE = regexp.MustCompile("^[A-Za-z0-9_-]+$")

var skillNameRE = regexp.MustCompile(`^[A-Za-z0-9_-][A-Za-z0-9_.-]*$`)

func invalid(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrInvalid, fmt.Sprintf(format, args...))
}
