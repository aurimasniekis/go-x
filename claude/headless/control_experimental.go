package headless

import (
	"context"
	"encoding/json"
)

// SetMaxThinkingTokens changes the thinking budget; n <= 0 returns to the
// session's default.
//
// Experimental: the set_max_thinking_tokens request is not part of the
// documented CLI; the TypeScript SDK sends it.
func (s *Session) SetMaxThinkingTokens(ctx context.Context, n int) error {
	var v any
	if n > 0 {
		v = n
	}
	_, err := s.control(ctx, "set_max_thinking_tokens", map[string]any{"max_thinking_tokens": v})
	return err
}

// ApplyFlagSettings applies settings to the running session as if they
// had been passed with --settings; a key set to null clears an earlier
// value. settings must marshal to a JSON object.
//
// Experimental: the apply_flag_settings request is not part of the
// documented CLI; the TypeScript SDK sends it.
func (s *Session) ApplyFlagSettings(ctx context.Context, settings any) error {
	_, err := s.control(ctx, "apply_flag_settings", map[string]any{"settings": settings})
	return err
}

// SetMCPServers replaces the MCP servers added at run time with servers,
// and returns the CLI's report of what was added, removed and failed.
//
// Experimental: the mcp_set_servers request is not part of the
// documented CLI; the TypeScript SDK sends it.
func (s *Session) SetMCPServers(ctx context.Context, servers map[string]MCPServer) (json.RawMessage, error) {
	if servers == nil {
		servers = map[string]MCPServer{}
	}
	return s.control(ctx, "mcp_set_servers", map[string]any{"servers": servers})
}

// ReloadPlugins reloads plugins and returns what the CLI reports.
//
// Experimental: the reload_plugins request is not part of the documented
// CLI; the TypeScript SDK sends it.
func (s *Session) ReloadPlugins(ctx context.Context) (json.RawMessage, error) {
	return s.control(ctx, "reload_plugins", nil)
}
