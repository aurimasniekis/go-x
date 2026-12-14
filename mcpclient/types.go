package mcpclient

import (
	"encoding/json"
	"strings"
	"time"
)

// Key identifies one pooled session: the owner it belongs to and the server
// it talks to. Sessions are never shared between owners, because upstream
// sessions may hold state (logins, cursors, open files).
type Key struct {
	// Owner is the caller's own identifier, for example a run or user ID.
	Owner string
	// Server is [Server.ID].
	Server string
}

// Server describes one upstream MCP server. The pool keeps sessions and
// concurrency slots by [Server.ID]; everything else is a limit or is handed
// to the [Dial] function. A Server is a plain value and is passed on every
// call, so the caller can change it between calls (see [Server.Revision]).
type Server struct {
	// ID identifies the server in session keys and slot accounting. It is
	// required and must stay stable for the server.
	ID string
	// Slug is the short name used in namespaced tool names and error texts;
	// see [SplitName] for the allowed form. Default: ID. The pool does not
	// check that slugs are unique; two servers with one slug offer the same
	// namespaced names, which the caller must avoid.
	Slug string
	// URL and Headers are for the [Dial] function (see [HTTPTransport]);
	// the pool does not read them.
	URL     string
	Headers map[string]string
	// Revision tells the pool when the server's configuration changed: a
	// session opened for another revision is closed and reopened, so every
	// caller must pass the current value (see [Pool]). Default: empty.
	Revision string
	// MaxResult overrides the pool's result limit (see [WithMaxResult])
	// when positive. It applies to the marshaled result; a [Dial] function
	// other than [HTTPTransport] has no cap on the upstream body.
	MaxResult int64
	// MaxConcurrent overrides the pool's per-server concurrent call limit
	// (see [WithPerServer]) when positive.
	MaxConcurrent int
	// CallTimeout overrides the pool's call timeout (see [WithCallTimeout])
	// when positive.
	CallTimeout time.Duration
}

func (s Server) slug() string {
	if s.Slug != "" {
		return s.Slug
	}
	return s.ID
}

// Tool is one tool an upstream server offers.
type Tool struct {
	// Server is the slug of the server that offers the tool.
	Server string
	// Name is the tool's own name, the one to pass to [Pool.Call].
	Name string
	// Title and Description are the upstream's texts, unmodified.
	Title       string
	Description string
	// InputSchema is the tool's JSON Schema for its arguments.
	InputSchema json.RawMessage
	// ReadOnly is the upstream's read-only hint.
	ReadOnly bool
}

// QualifiedName returns the namespaced name, see [Namespace].
func (t Tool) QualifiedName() string { return Namespace(t.Server, t.Name) }

// Usable reports whether [Tool.QualifiedName] is accepted by model APIs and
// round-trips through [SplitName]: valid slug, valid tool name and at most
// [MaxNameLength] characters in all.
func (t Tool) Usable() bool {
	return validSlug(t.Server) && validToolName(t.Name) && len(t.QualifiedName()) <= MaxNameLength
}

// Result is the outcome of a tool call that reached the tool. A tool that
// ran and failed has IsError set; it is not a Go error, because the model is
// meant to read it.
type Result struct {
	// IsError is the upstream's isError flag.
	IsError bool
	// JSON is the whole MCP tool result (content, structured content,
	// isError), at most the result limit long.
	JSON json.RawMessage
}

// Text returns the text blocks of the result's content joined by newlines,
// and nothing for a result without text content.
func (r *Result) Text() string {
	if r == nil {
		return ""
	}
	var v struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
	}
	if json.Unmarshal(r.JSON, &v) != nil {
		return ""
	}
	var parts []string
	for _, c := range v.Content {
		if c.Type == "text" {
			parts = append(parts, c.Text)
		}
	}
	return strings.Join(parts, "\n")
}
