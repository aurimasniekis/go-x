package headless

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"iter"
)

// Start starts a claude session that reads prompts from [Session.Send]
// until [Session.CloseInput] or [Session.Close]. It sends the initialize
// request (agents, hooks and other callbacks travel in it) and returns
// once the CLI has answered. ctx bounds only the start; the session lives
// until Close or until claude exits. Call Close when done.
//
// It returns an error wrapping [ErrInvalidOption] for invalid options,
// [ErrNotFound] when there is no claude, a [*VersionError] for a CLI
// older than WithMinVersion, an [*ExitError] when claude exits before
// answering (for example [ErrUnsupportedFlag] for a flag it does not
// know), or ctx's error.
func (c *Client) Start(ctx context.Context, opts ...Option) (*Session, error) {
	return c.start(ctx, opts, false)
}

// Turn yields the messages of the running turn, up to and including its
// [*Result]. If the session ends first, or ctx ends, the last pair is
// (nil, err): the session's error, [ErrNoResult], or ctx's error.
// Breaking out early leaves the rest of the turn for the next reader.
func (s *Session) Turn(ctx context.Context) iter.Seq2[Message, error] {
	return func(yield func(Message, error) bool) {
		for {
			m, err := s.next(ctx)
			if errors.Is(err, errEnd) {
				err = s.Wait()
				if err == nil {
					err = ErrNoResult
				}
			}
			if err != nil {
				yield(nil, err)
				return
			}
			if !yield(m, nil) {
				return
			}
			if _, ok := m.(*Result); ok {
				return
			}
		}
	}
}

// Ask sends text and reads the turn it starts, returning its result.
// Messages of the turn other than the result are discarded. When the
// result is an error, Ask returns both the *Result and a [*ResultError];
// otherwise the errors of Send and Turn.
func (s *Session) Ask(ctx context.Context, text string) (*Result, error) {
	if _, err := s.SendText(ctx, text); err != nil {
		return nil, err
	}
	for m, err := range s.Turn(ctx) {
		if err != nil {
			return nil, err
		}
		if r, ok := m.(*Result); ok {
			rerr := r.Err()
			return r, rerr
		}
	}
	return nil, ErrNoResult // not reached: Turn ends with a result or an error
}

// Control sends a control request with the given subtype and waits for
// the answer, which it returns as JSON. payload, if not nil, must marshal
// to a JSON object; its fields are sent next to "subtype". It is the
// escape hatch for requests without a method.
//
// It returns a [*ControlError] when the CLI answers with an error,
// [ErrClosed] after CloseInput or the end of the session, or ctx's error.
// Every control method returns the same errors.
func (s *Session) Control(ctx context.Context, subtype string, payload any) (json.RawMessage, error) {
	return s.control(ctx, subtype, payload)
}

// Interrupt stops the running turn, which then ends with a result. With
// cancelQueued, prompts queued behind it are dropped too. CLIs with the
// "interrupt_receipt_v1" capability (2.1.205 and later) answer with a
// receipt saying what was still queued and what was canceled; older ones
// answer with an empty object.
func (s *Session) Interrupt(ctx context.Context, cancelQueued bool) (json.RawMessage, error) {
	var payload any
	if cancelQueued {
		payload = map[string]bool{"cancel_queued": true}
	}
	return s.control(ctx, "interrupt", payload)
}

// SetPermissionMode changes the permission mode.
func (s *Session) SetPermissionMode(ctx context.Context, m PermissionMode) error {
	_, err := s.control(ctx, "set_permission_mode", map[string]any{"mode": m})
	return err
}

// SetModel changes the model for the next turns; "" returns to the
// default.
func (s *Session) SetModel(ctx context.Context, model string) error {
	var v any
	if model != "" {
		v = model
	}
	_, err := s.control(ctx, "set_model", map[string]any{"model": v})
	return err
}

// MCPServerStatus is the state of one MCP server, from MCPStatus.
type MCPServerStatus struct {
	// Name is the server's name.
	Name string `json:"name"`
	// Status is "connected", "failed", "needs-auth", "pending" or
	// "disabled".
	Status string `json:"status"`
	// Error explains a failure.
	Error string `json:"error,omitempty"`
	// Raw is the whole entry, with server info, tools and configuration.
	Raw json.RawMessage `json:"-"`
}

// MCPStatus returns the state of every MCP server.
func (s *Session) MCPStatus(ctx context.Context) ([]MCPServerStatus, error) {
	resp, err := s.control(ctx, "mcp_status", nil)
	if err != nil {
		return nil, err
	}
	var w struct {
		Servers []json.RawMessage `json:"mcpServers"`
	}
	if err := json.Unmarshal(resp, &w); err != nil {
		return nil, fmt.Errorf("headless: mcp_status response: %w", err)
	}
	out := make([]MCPServerStatus, 0, len(w.Servers))
	for _, raw := range w.Servers {
		st := MCPServerStatus{Raw: raw}
		_ = json.Unmarshal(raw, &st)
		out = append(out, st)
	}
	return out, nil
}

// ContextUsage returns a breakdown of the context window by category, as
// the CLI reports it, as JSON. [Session.ContextBreakdown] decodes it.
func (s *Session) ContextUsage(ctx context.Context) (json.RawMessage, error) {
	return s.control(ctx, "get_context_usage", nil)
}

// ContextCategory is one slice of the context window: system prompt,
// tools, messages, free space and so on.
type ContextCategory struct {
	Name     string `json:"name"`
	Tokens   int64  `json:"tokens"`
	Color    string `json:"color,omitempty"`
	Deferred bool   `json:"isDeferred,omitempty"`
}

// ContextBreakdown is the CLI's report of how full the context window is.
// Fields the CLI does not send are zero; Raw holds the whole answer.
type ContextBreakdown struct {
	Categories []ContextCategory `json:"categories"`
	// TotalTokens is the number of tokens in use.
	TotalTokens int64 `json:"totalTokens"`
	// MaxTokens is the usable limit; RawMaxTokens is the model's window.
	MaxTokens    int64 `json:"maxTokens"`
	RawMaxTokens int64 `json:"rawMaxTokens"`
	// Percentage is TotalTokens as a share of MaxTokens, 0 to 100.
	Percentage float64 `json:"percentage"`
	Model      string  `json:"model,omitempty"`
	// Raw is the whole response, with the fields this type leaves out.
	Raw json.RawMessage `json:"-"`
}

// ContextBreakdown returns [Session.ContextUsage] decoded: the categories,
// the tokens in use and the limit.
func (s *Session) ContextBreakdown(ctx context.Context) (*ContextBreakdown, error) {
	raw, err := s.ContextUsage(ctx)
	if err != nil {
		return nil, err
	}
	b := &ContextBreakdown{Raw: raw}
	if err := json.Unmarshal(raw, b); err != nil {
		return nil, fmt.Errorf("headless: get_context_usage response: %w", err)
	}
	return b, nil
}

// RewindFiles restores the files Claude changed to their state at the
// user message with the given UUID (from Send). The CLI must track file
// changes (CLAUDE_CODE_ENABLE_SDK_FILE_CHECKPOINTING=true, see WithEnv).
func (s *Session) RewindFiles(ctx context.Context, userMessageID string) error {
	_, err := s.control(ctx, "rewind_files", map[string]any{"user_message_id": userMessageID})
	return err
}

// ReconnectMCPServer reconnects a disconnected or failed MCP server.
func (s *Session) ReconnectMCPServer(ctx context.Context, name string) error {
	_, err := s.control(ctx, "mcp_reconnect", map[string]any{"serverName": name})
	return err
}

// ToggleMCPServer enables or disables an MCP server.
func (s *Session) ToggleMCPServer(ctx context.Context, name string, enabled bool) error {
	_, err := s.control(ctx, "mcp_toggle", map[string]any{"serverName": name, "enabled": enabled})
	return err
}

// StopTask stops a background task, named by the TaskID of a
// [*TaskEvent].
func (s *Session) StopTask(ctx context.Context, taskID string) error {
	_, err := s.control(ctx, "stop_task", map[string]any{"task_id": taskID})
	return err
}
