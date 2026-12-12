package headless

import (
	"encoding/json"
	"fmt"
)

// Priority says when a prompt sent while a turn is running is taken up.
type Priority string

// Priorities. The CLI's default is PriorityNext.
const (
	// PriorityNow interrupts the running turn.
	PriorityNow Priority = "now"
	// PriorityNext runs after the running turn.
	PriorityNext Priority = "next"
	// PriorityLater runs when the queue is otherwise empty.
	PriorityLater Priority = "later"
)

// Prompt is a user message for [Session.Send].
type Prompt struct {
	// Text is the message, used when Content is empty.
	Text string
	// Content holds content blocks such as [TextBlock], [ImageBlock] and
	// [DocumentBlock]. It takes precedence over Text.
	Content []ContentBlock
	// UUID identifies the message, for example for RewindFiles; Send
	// generates one when it is empty.
	UUID string
	// Priority is empty for the CLI's default.
	Priority Priority
}

// line returns the stream-json line for p.
func (p Prompt) line() ([]byte, error) {
	var content any = p.Text
	if len(p.Content) > 0 {
		content = p.Content
	}
	data, err := json.Marshal(struct {
		Type            string   `json:"type"`
		Message         any      `json:"message"`
		ParentToolUseID *string  `json:"parent_tool_use_id"`
		SessionID       string   `json:"session_id"`
		UUID            string   `json:"uuid,omitempty"`
		Priority        Priority `json:"priority,omitempty"`
	}{
		Type:      TypeUser,
		Message:   map[string]any{"role": "user", "content": content},
		SessionID: "",
		UUID:      p.UUID,
		Priority:  p.Priority,
	})
	if err != nil {
		return nil, fmt.Errorf("headless: prompt: %w", err)
	}
	return data, nil
}
