package mcpserver_test

import (
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/mcpserver"
)

// permissionTools are two tools with a permission and one without.
func permissionTools() []mcpserver.Tool {
	tool := func(name, permission string) mcpserver.Tool {
		return mcpserver.Tool{Name: name, Class: mcpserver.ClassRead, Method: "GET", Path: "/" + name, Permission: permission}
	}
	return []mcpserver.Tool{tool("list_notes", "notes:read"), tool("list_users", "users:read"), tool("ping", "")}
}

func TestWithPermissionFilter(t *testing.T) {
	t.Parallel()
	grants := func(permissions ...string) func(context.Context, string) bool {
		return func(_ context.Context, p string) bool { return slices.Contains(permissions, p) }
	}
	only := func(names ...string) mcpserver.Option {
		return mcpserver.WithToolFilter(mcpserver.AllowNames(names...))
	}
	tests := []struct {
		name string
		opts []mcpserver.Option
		want []string
	}{
		{"granted permission only", []mcpserver.Option{mcpserver.WithPermissionFilter(grants("notes:read"))}, []string{"list_notes"}},
		{"empty permission granted", []mcpserver.Option{mcpserver.WithPermissionFilter(grants(""))}, []string{"ping"}},
		{"nil check", []mcpserver.Option{mcpserver.WithPermissionFilter(nil)}, []string{"list_notes", "list_users", "ping"}},
		{
			"tool filter first",
			[]mcpserver.Option{only("list_users", "ping"), mcpserver.WithPermissionFilter(grants("notes:read", "users:read"))},
			[]string{"list_users"},
		},
		{
			"permission filter first",
			[]mcpserver.Option{mcpserver.WithPermissionFilter(grants("notes:read", "users:read")), only("list_users", "ping")},
			[]string{"list_users"},
		},
		{
			"panic hides the tool",
			[]mcpserver.Option{mcpserver.WithPermissionFilter(func(_ context.Context, p string) bool {
				if p == "users:read" {
					panic("boom")
				}
				return true
			})},
			[]string{"list_notes", "ping"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			api := &callCounter{}
			logged := &strings.Builder{}
			opts := append(slices.Clone(tc.opts), mcpserver.WithLogger(slog.New(slog.NewTextHandler(logged, nil))))
			s, err := mcpserver.New(nil, permissionTools(), mcpserver.InProcess(api.Handler()), opts...)
			if err != nil {
				t.Fatal(err)
			}
			h := s.Handler(mcpserver.HandlerOptions{AllowUnauthenticated: true})

			list := post(h, rpc("tools/list", "{}"), nil).Body.String()
			var offered []string
			for _, tl := range s.ToolsFor(t.Context()) {
				offered = append(offered, tl.Name)
			}
			if !slices.Equal(offered, tc.want) {
				t.Errorf("ToolsFor = %v, want %v", offered, tc.want)
			}
			missing := post(h, rpc("tools/call", `{"name":"nonexistent","arguments":{}}`), nil).Body.String()
			for _, tl := range permissionTools() {
				allowed := slices.Contains(tc.want, tl.Name)
				if got := strings.Contains(list, `"name":"`+tl.Name+`"`); got != allowed {
					t.Errorf("%s listed = %v, want %v: %s", tl.Name, got, allowed, list)
				}
				got := post(h, rpc("tools/call", `{"name":"`+tl.Name+`","arguments":{}}`), nil).Body.String()
				if hidden := strings.Contains(got, "unknown tool"); hidden == allowed {
					t.Errorf("%s callable = %v, want %v: %s", tl.Name, !hidden, allowed, got)
				}
				// A hidden tool answers exactly like a name that does not exist.
				if !allowed && strings.ReplaceAll(got, tl.Name, "X") != strings.ReplaceAll(missing, "nonexistent", "X") {
					t.Errorf("hidden %s answers %s, unlike an unknown tool: %s", tl.Name, got, missing)
				}
			}
			if got := len(api.seen()); got != len(tc.want) {
				t.Errorf("the API saw %d calls, want %d", got, len(tc.want))
			}
			if tc.name == "panic hides the tool" && !strings.Contains(logged.String(), "tool filter panicked") {
				t.Errorf("log = %q", logged)
			}
		})
	}
}
