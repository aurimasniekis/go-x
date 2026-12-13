package hooks

import (
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/claude/settings"
)

// Registration is one session's credentials, returned by
// [Server.Register]. Pass its Env to the child process and its Settings to
// Claude Code.
type Registration struct {
	// Session is the registered session name.
	Session string
	// Token is the session's secret. Do not log it.
	Token string

	server *Server
}

// Env returns the environment variables the child needs ([EnvAddr] and
// [EnvToken]) so the commands Claude runs can find the server. It returns
// [ErrNotServing] when the server has no address yet (set Server.Network
// and Server.Address, or call Serve first).
func (r Registration) Env() (map[string]string, error) {
	if r.server == nil {
		return nil, ErrNotServing
	}
	r.server.mu.Lock()
	network, address := r.server.Network, r.server.Address
	r.server.mu.Unlock()
	if network == "" || address == "" {
		return nil, ErrNotServing
	}
	return map[string]string{EnvAddr: network + ":" + address, EnvToken: r.Token}, nil
}

// Settings returns the Claude Code configuration that routes its hooks,
// status line and MCP servers to the server: a hook for each event with a
// function ([Server.OnHook]), a status line when [Server.OnStatusLine] is
// set, and a stdio MCP server for each [Server.OnMCP] name.
//
// Each entry runs binary with args followed by a subcommand word the
// host's main must route: "hook" to [RunHook], "statusline" to
// [RunStatusLine], and "mcp <name>" to [RelayMCP]. None of the entries
// carries the token: Claude Code starts the commands and MCP servers with
// its own environment, so start Claude with the variables of
// [Registration.Env] and keep the token out of settings files and argv.
// Hooks get a timeout of the server's limit for the event
// ([Server.HookTimeout], [Server.PermissionTimeout]) plus a margin, so the
// server answers (a PermissionRequest with a deny) before Claude gives up.
// The PermissionRequest hook also gets a static fallback that prints a
// deny if the command itself cannot run or fails, so a missing binary
// fails closed; its output is printed only when the command succeeds.
//
// It returns [ErrNotServing] like [Registration.Env].
func (r Registration) Settings(binary string, args ...string) (*settings.Settings, settings.MCPConfig, error) {
	if _, err := r.Env(); err != nil {
		return nil, settings.MCPConfig{}, err
	}
	command := func(more ...string) string {
		parts := []string{settings.ShellQuote(binary)}
		for _, a := range append(slices.Clone(args), more...) {
			parts = append(parts, settings.ShellQuote(a))
		}
		return strings.Join(parts, " ")
	}

	r.server.mu.Lock()
	events := slices.Sorted(maps.Keys(r.server.hooks))
	hasStatus := r.server.status != nil
	names := slices.Sorted(maps.Keys(r.server.mcp))
	r.server.mu.Unlock()

	s := &settings.Settings{}
	if len(events) > 0 {
		s.Hooks = settings.Hooks{}
	}
	for _, e := range events {
		cmd := command("hook")
		if e == HookPermissionRequest {
			// Capture the output so a command that wrote something and then
			// failed does not leave two JSON objects.
			cmd = "o=$(" + cmd + ") && printf '%s' \"$o\" || printf '%s' " + settings.ShellQuote(staticDeny)
		}
		timeout := int((r.server.hookTimeout(e) + hookMargin + time.Second - 1) / time.Second)
		s.Hooks.Add(settings.HookEvent(e), "", settings.Hook{Type: settings.HookCommand, Command: cmd, Timeout: timeout})
	}
	if hasStatus {
		s.StatusLine = &settings.StatusLine{Command: command("statusline")}
	}
	mcp := settings.MCPConfig{Servers: map[string]settings.MCPServer{}}
	for _, n := range names {
		mcp.Servers[n] = settings.MCPServer{
			Type:    settings.TransportStdio,
			Command: binary,
			Args:    append(slices.Clone(args), "mcp", n),
		}
	}
	return s, mcp, nil
}

// staticDeny is the PermissionRequest answer printed when the relay
// command cannot run at all.
const staticDeny = `{"hookSpecificOutput":{"hookEventName":"PermissionRequest","decision":{"behavior":"deny","message":"permission relay unavailable"}}}`
