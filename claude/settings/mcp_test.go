package settings_test

import (
	"bytes"
	"encoding/json"
	"errors"
	"testing"

	"github.com/aurimasniekis/go-x/claude/settings"
)

const fullMCP = `{
  "mcpServers": {
    "local": {"command": "server", "args": ["--stdio"], "env": {"TOKEN": "${TOKEN}"}, "alwaysLoad": true},
    "remote": {"type": "http", "url": "https://mcp.example.com/mcp", "headers": {"Authorization": "Bearer ${TOKEN}"}, "timeout": 600000, "oauth": {"clientId": "x"}},
    "socket": {"type": "ws", "url": "wss://example.com", "headersHelper": "auth-headers"}
  },
  "futureTopLevel": true
}`

func TestParseMCPConfig(t *testing.T) {
	t.Parallel()
	c, err := settings.ParseMCPConfig([]byte(fullMCP))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("Validate: %v", err)
	}
	if c.Servers["remote"].Type != settings.TransportHTTP || string(c.Servers["remote"].Extra["oauth"]) != `{"clientId":"x"}` {
		t.Fatalf("decoded %+v", c.Servers["remote"])
	}
	out, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	if !jsonEqual(t, out, []byte(fullMCP)) {
		t.Fatalf("round trip changed the document:\n%s", out)
	}
	empty, err := json.Marshal(settings.MCPConfig{})
	if err != nil || string(empty) != `{"mcpServers":{}}` {
		t.Fatalf("empty MCPConfig = %s, %v", empty, err)
	}
	for _, in := range []string{`[]`, `{"mcpServers":[]}`, `{"mcpServers":{"a":1}}`} {
		if _, err := settings.ParseMCPConfig([]byte(in)); !errors.Is(err, settings.ErrSyntax) {
			t.Errorf("ParseMCPConfig(%s) = %v, want ErrSyntax", in, err)
		}
	}
}

func TestMCPConfigValidate(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		server   settings.MCPServer
		srvName  string
		wantPath string
		wantErr  error
	}{
		{name: "bad name", srvName: "a b", server: settings.MCPServer{Command: "x"}, wantPath: `mcpServers["a b"]`, wantErr: settings.ErrInvalid},
		{name: "stdio needs command", server: settings.MCPServer{}, wantPath: "mcpServers.s.command", wantErr: settings.ErrInvalid},
		{name: "url without type", server: settings.MCPServer{Command: "x", URL: "https://x"}, wantPath: "mcpServers.s.url", wantErr: settings.ErrConflict},
		{name: "stdio headers helper", server: settings.MCPServer{Type: settings.TransportStdio, Command: "x", HeadersHelper: "h"}, wantPath: "mcpServers.s.headersHelper", wantErr: settings.ErrConflict},
		{name: "stdio env", server: settings.MCPServer{Command: "x", Env: map[string]string{"": "v"}}, wantPath: `mcpServers.s.env[""]`, wantErr: settings.ErrInvalid},
		{name: "http needs url", server: settings.MCPServer{Type: settings.TransportHTTP}, wantPath: "mcpServers.s.url", wantErr: settings.ErrInvalid},
		{name: "sse with command", server: settings.MCPServer{Type: settings.TransportSSE, URL: "u", Args: []string{}}, wantPath: "mcpServers.s.args", wantErr: settings.ErrConflict},
		{name: "unknown transport", server: settings.MCPServer{Type: "grpc"}, wantPath: "mcpServers.s.type", wantErr: settings.ErrInvalid},
		{name: "timeout", server: settings.MCPServer{Command: "x", Timeout: -1}, wantPath: "mcpServers.s.timeout", wantErr: settings.ErrInvalid},
		{name: "extra conflict", server: settings.MCPServer{Command: "x", Extra: map[string]json.RawMessage{"url": json.RawMessage(`"u"`)}}, wantPath: "mcpServers.s.url", wantErr: settings.ErrConflict},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			name := tt.srvName
			if name == "" {
				name = "s"
			}
			c := settings.MCPConfig{Servers: map[string]settings.MCPServer{name: tt.server}}
			ps := settings.Problems(c.Validate())
			if len(ps) != 1 || ps[0].Path != tt.wantPath || !errors.Is(ps[0], tt.wantErr) {
				t.Fatalf("problems = %v, want one at %q wrapping %v", ps, tt.wantPath, tt.wantErr)
			}
		})
	}
	var nilConfig *settings.MCPConfig
	if err := nilConfig.Validate(); err != nil {
		t.Fatalf("nil Validate = %v", err)
	}
}

// FuzzParseMCPConfig checks that ParseMCPConfig never panics and that
// parse, marshal, parse reaches a fixpoint.
func FuzzParseMCPConfig(f *testing.F) {
	f.Add(fullMCP)
	f.Add(`{"mcpServers":{}}`)
	f.Add(`{"mcpServers":{"a":{"type":"x","Command":1}}}`)
	f.Fuzz(func(t *testing.T, in string) {
		c, err := settings.ParseMCPConfig([]byte(in))
		if err != nil {
			return
		}
		_ = c.Validate()
		once, err := json.Marshal(c)
		if err != nil {
			t.Fatalf("Marshal: %v", err)
		}
		c2, err := settings.ParseMCPConfig(once)
		if err != nil {
			t.Fatalf("reparse %s: %v", once, err)
		}
		twice, err := json.Marshal(c2)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(once, twice) {
			t.Fatalf("not a fixpoint:\n%s\n%s", once, twice)
		}
	})
}
