package settings

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/aurimasniekis/go-x/claude/settings/internal/jsonobj"
)

// Transport is how Claude Code reaches an MCP server.
type Transport string

// MCP transports.
const (
	// TransportStdio starts the server as a local process. An empty
	// Transport means stdio too.
	TransportStdio Transport = "stdio"
	// TransportHTTP is streamable HTTP.
	TransportHTTP Transport = "http"
	// TransportSSE is HTTP with server-sent events.
	TransportSSE Transport = "sse"
	// TransportWS is a WebSocket.
	TransportWS Transport = "ws"
)

// MCPServer is one MCP server definition. Stdio servers use Command,
// Args and Env; http, sse and ws servers use URL, Headers and
// HeadersHelper.
//
// Claude Code expands ${VAR} and ${VAR:-default} in Command, Args, Env,
// URL and Headers: reference secrets by name instead of writing them into
// the file, and pass their values through [Launch.SecretEnv].
//
// Keys without a typed field, such as "oauth", round-trip through Extra.
// Not safe for concurrent mutation.
type MCPServer struct {
	// Type is the transport; empty means stdio.
	Type Transport `json:"type,omitempty"`
	// Command starts a stdio server. Required for stdio.
	Command string `json:"command,omitempty"`
	// Args are the stdio server's arguments.
	Args []string `json:"args,omitempty"`
	// Env adds environment variables for a stdio server.
	Env map[string]string `json:"env,omitempty"`
	// URL is a remote server's endpoint. Required for http, sse and ws.
	URL string `json:"url,omitempty"`
	// Headers are sent to a remote server.
	Headers map[string]string `json:"headers,omitempty"`
	// HeadersHelper is a shell command that prints extra headers as JSON.
	HeadersHelper string `json:"headersHelper,omitempty"`
	// Timeout is the tool-call timeout in milliseconds; zero means the
	// default.
	Timeout int `json:"timeout,omitempty"`
	// AlwaysLoad loads the server's tools up front instead of on demand.
	AlwaysLoad bool `json:"alwaysLoad,omitempty"`
	// Extra holds every other key as raw JSON.
	Extra map[string]json.RawMessage `json:"-"`
}

// MarshalJSON encodes m with sorted keys, Extra included.
func (m MCPServer) MarshalJSON() ([]byte, error) {
	type plain MCPServer
	return jsonobj.Marshal((*plain)(&m), m.Extra)
}

// UnmarshalJSON decodes a server definition; unknown keys go to Extra.
// It returns an error wrapping [ErrSyntax] for malformed input.
func (m *MCPServer) UnmarshalJSON(data []byte) error {
	type plain MCPServer
	var v plain
	extra, err := jsonobj.Unmarshal(data, &v)
	if err != nil {
		return fmt.Errorf("%w: mcp server: %w", ErrSyntax, err)
	}
	v.Extra = extra
	*m = MCPServer(v)
	return nil
}

// validate reports problems with m at path at.
func (m *MCPServer) validate(ps *problems, at string) {
	remote := func() {
		if m.URL == "" {
			ps.addf(field(at, "url"), ErrInvalid, "%s servers need a url", m.Type)
		}
		foreign(ps, at, string(m.Type), []string{"command", "args", "env"}, m.Command != "", m.Args != nil, m.Env != nil)
	}
	switch m.Type {
	case "", TransportStdio:
		if m.Command == "" {
			ps.addf(field(at, "command"), ErrInvalid, "stdio servers need a command (a url without a type is read as stdio)")
		}
		foreign(ps, at, "stdio", []string{"url", "headers", "headersHelper"}, m.URL != "", m.Headers != nil, m.HeadersHelper != "")
		checkEnv(ps, field(at, "env"), m.Env)
	case TransportHTTP, TransportSSE, TransportWS:
		remote()
	default:
		ps.addf(field(at, "type"), ErrInvalid, "unknown transport %q", m.Type)
	}
	if m.Timeout < 0 {
		ps.addf(field(at, "timeout"), ErrInvalid, "negative timeout %d", m.Timeout)
	}
	checkExtra(ps, at, m.Extra, jsonobj.Keys[MCPServer](), nil)
}

// foreign reports each names[i] whose set[i] is true as a field that
// servers of transport do not have.
func foreign(ps *problems, at, transport string, names []string, set ...bool) {
	for i, name := range names {
		if set[i] {
			ps.addf(field(at, name), ErrConflict, "%s is not a field of %s servers", name, transport)
		}
	}
}

// clone returns a deep copy of m.
func (m *MCPServer) clone() MCPServer {
	c := *m
	c.Args = slices.Clone(m.Args)
	c.Env = maps.Clone(m.Env)
	c.Headers = maps.Clone(m.Headers)
	c.Extra = jsonobj.Clone(m.Extra)
	return c
}

// MCPConfig is an MCP configuration file: .mcp.json, or a file passed
// with --mcp-config. The zero MCPConfig has no servers.
//
// Keys without a typed field round-trip through Extra. Not safe for
// concurrent mutation.
type MCPConfig struct {
	// Servers maps server names (letters, digits, '_' and '-') to their
	// definitions.
	Servers map[string]MCPServer `json:"mcpServers"`
	// Extra holds every other top-level key as raw JSON.
	Extra map[string]json.RawMessage `json:"-"`
}

// ParseMCPConfig decodes an MCP configuration file. It does not validate;
// see [MCPConfig.Validate]. It returns an error wrapping [ErrSyntax] for
// malformed input.
func ParseMCPConfig(data []byte) (*MCPConfig, error) {
	var c MCPConfig
	if err := c.UnmarshalJSON(data); err != nil {
		return nil, err
	}
	return &c, nil
}

// MarshalJSON encodes c with sorted keys, Extra included. mcpServers is
// always present.
func (c MCPConfig) MarshalJSON() ([]byte, error) {
	type plain MCPConfig
	if c.Servers == nil {
		c.Servers = map[string]MCPServer{}
	}
	return jsonobj.Marshal((*plain)(&c), c.Extra)
}

// UnmarshalJSON decodes an MCP configuration; unknown keys go to Extra.
// It returns an error wrapping [ErrSyntax] for malformed input.
func (c *MCPConfig) UnmarshalJSON(data []byte) error {
	type plain MCPConfig
	var v plain
	extra, err := jsonobj.Unmarshal(data, &v)
	if err != nil {
		return fmt.Errorf("%w: mcp config: %w", ErrSyntax, err)
	}
	v.Extra = extra
	*c = MCPConfig(v)
	return nil
}

// Validate reports invalid server names and definitions whose fields do
// not match their transport (a stdio server needs a command and no url;
// http, sse and ws need a url and no command). It returns nil or the
// problems joined, each a [*ValidationError]. A nil c is valid.
func (c *MCPConfig) Validate() error {
	var ps problems
	c.validate(&ps, "")
	return ps.err()
}

// validate reports problems with c at path at.
func (c *MCPConfig) validate(ps *problems, at string) {
	if c == nil {
		return
	}
	sp := field(at, "mcpServers")
	for _, name := range sortedKeys(c.Servers) {
		if !mcpNameOK(name) {
			ps.addf(field(sp, name), ErrInvalid, "invalid server name %q: use letters, digits, '_' and '-'", name)
		}
		s := c.Servers[name]
		s.validate(ps, field(sp, name))
	}
	checkExtra(ps, at, c.Extra, jsonobj.Keys[MCPConfig](), nil)
}

// empty reports whether c has nothing to write.
func (c *MCPConfig) empty() bool {
	return c == nil || len(c.Servers) == 0 && len(c.Extra) == 0
}

// clone returns a deep copy of c, or nil.
func (c *MCPConfig) clone() *MCPConfig {
	if c == nil {
		return nil
	}
	out := &MCPConfig{Extra: jsonobj.Clone(c.Extra)}
	if c.Servers != nil {
		out.Servers = make(map[string]MCPServer, len(c.Servers))
		for k := range c.Servers {
			srv := c.Servers[k]
			out.Servers[k] = srv.clone()
		}
	}
	return out
}
