package mcpserver

import (
	"fmt"
	"strings"
)

// Markdown renders a reference of the tools and resources: a table of
// tool, class, method and path, permission and description, then a list of
// the resources. Keep a copy in the application's documentation and test
// that it matches, so the reference never drifts from the API.
func (s *Server) Markdown() string {
	var b strings.Builder
	b.WriteString("| Tool | Class | Operation | Permission | Description |\n")
	b.WriteString("| ---- | ----- | --------- | ---------- | ----------- |\n")
	for i := range s.tools {
		t := &s.tools[i]
		perm := "-"
		if t.Permission != "" {
			perm = "`" + cell(t.Permission) + "`"
		}
		class := t.Class.String()
		if t.Class == ClassDestructive {
			class = "**" + class + "**"
		}
		fmt.Fprintf(&b, "| `%s` | %s | `%s %s` | %s | %s |\n",
			t.Name, class, t.Method, cell(t.Path), perm, cell(t.Description))
	}
	if len(s.resources) > 0 {
		b.WriteString("\nResources:\n\n")
		for _, r := range s.resources {
			fmt.Fprintf(&b, "- `%s`", cell(r.URI))
			if text := firstOf(r.Title, r.Name); text != "" {
				b.WriteString(": " + cell(text))
			}
			if r.Description != "" {
				b.WriteString(". " + cell(r.Description))
			}
			b.WriteString("\n")
		}
	}
	return b.String()
}

// cell makes text safe for one table cell.
func cell(s string) string {
	s = strings.Join(strings.Fields(s), " ")
	s = strings.ReplaceAll(s, "|", "\\|")
	return strings.ReplaceAll(s, "`", "'")
}
