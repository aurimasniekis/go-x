package headless

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"strings"
)

// ContentBlock is one block of a message's content: text, thinking, a tool
// call or result, an image or a document. Assistant and user messages
// carry them, and Prompt sends them.
//
// The implementations are the *Block types of this package; unknown kinds
// decode as [UnknownBlock]. Each marshals to its wire form, with its
// "type" field.
type ContentBlock interface {
	// BlockType returns the wire type, such as "text" or "tool_use".
	BlockType() string
	isContentBlock()
}

// TextBlock is plain text.
type TextBlock struct {
	Text string `json:"text"`
}

// ThinkingBlock is the model's visible reasoning.
type ThinkingBlock struct {
	Thinking  string `json:"thinking"`
	Signature string `json:"signature,omitempty"`
}

// RedactedThinkingBlock is reasoning the API returned encrypted.
type RedactedThinkingBlock struct {
	Data string `json:"data"`
}

// ToolUseBlock is a call of a client-side tool such as Bash or an MCP tool.
type ToolUseBlock struct {
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input,omitempty"`
}

// ToolResultBlock is the result of a tool call, sent back to the model in
// a user message. Content is a string or an array of blocks, as JSON.
type ToolResultBlock struct {
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content,omitempty"`
	IsError   bool            `json:"is_error,omitempty"`
}

// ServerToolUseBlock is a call of a tool the API runs itself, such as web
// search.
type ServerToolUseBlock struct {
	ID    string          `json:"id"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input,omitempty"`
}

// ServerToolResultBlock is the result of a server tool, whose wire type
// ends in "_tool_result", such as "web_search_tool_result".
type ServerToolResultBlock struct {
	// Type is the wire type.
	Type      string          `json:"-"`
	ToolUseID string          `json:"tool_use_id"`
	Content   json.RawMessage `json:"content,omitempty"`
}

// ImageBlock is an image, for example in a Prompt.
type ImageBlock struct {
	Source Source `json:"source"`
}

// DocumentBlock is a document such as a PDF or plain text.
type DocumentBlock struct {
	Source  Source `json:"source"`
	Title   string `json:"title,omitempty"`
	Context string `json:"context,omitempty"`
}

// Source is where an image or document comes from: inline data
// (Type "base64", with MediaType and Data), a URL (Type "url") or inline
// text (Type "text", with MediaType "text/plain" and Data).
type Source struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type,omitempty"`
	Data      string `json:"data,omitempty"`
	URL       string `json:"url,omitempty"`
}

// Base64Source returns a Source holding data inline, base64-encoded, with
// the given media type, such as "image/png" or "application/pdf".
func Base64Source(mediaType string, data []byte) Source {
	return Source{Type: "base64", MediaType: mediaType, Data: base64.StdEncoding.EncodeToString(data)}
}

// UnknownBlock is a block of a kind this package does not know, or one
// whose fields did not have the expected shape.
type UnknownBlock struct {
	// Type is the wire type.
	Type string
	// Raw is the block's JSON.
	Raw json.RawMessage
}

// BlockType returns "text".
func (TextBlock) BlockType() string { return "text" }

// BlockType returns "thinking".
func (ThinkingBlock) BlockType() string { return "thinking" }

// BlockType returns "redacted_thinking".
func (RedactedThinkingBlock) BlockType() string { return "redacted_thinking" }

// BlockType returns "tool_use".
func (ToolUseBlock) BlockType() string { return "tool_use" }

// BlockType returns "tool_result".
func (ToolResultBlock) BlockType() string { return "tool_result" }

// BlockType returns "server_tool_use".
func (ServerToolUseBlock) BlockType() string { return "server_tool_use" }

// BlockType returns the block's Type.
func (b ServerToolResultBlock) BlockType() string { return b.Type }

// BlockType returns "image".
func (ImageBlock) BlockType() string { return "image" }

// BlockType returns "document".
func (DocumentBlock) BlockType() string { return "document" }

// BlockType returns the block's Type.
func (b UnknownBlock) BlockType() string { return b.Type }

func (TextBlock) isContentBlock()             {}
func (ThinkingBlock) isContentBlock()         {}
func (RedactedThinkingBlock) isContentBlock() {}
func (ToolUseBlock) isContentBlock()          {}
func (ToolResultBlock) isContentBlock()       {}
func (ServerToolUseBlock) isContentBlock()    {}
func (ServerToolResultBlock) isContentBlock() {}
func (ImageBlock) isContentBlock()            {}
func (DocumentBlock) isContentBlock()         {}
func (UnknownBlock) isContentBlock()          {}

// MarshalJSON returns the block's wire form.
func (b TextBlock) MarshalJSON() ([]byte, error) {
	type plain TextBlock
	return withType("text", plain(b))
}

// MarshalJSON returns the block's wire form.
func (b ThinkingBlock) MarshalJSON() ([]byte, error) {
	type plain ThinkingBlock
	return withType("thinking", plain(b))
}

// MarshalJSON returns the block's wire form.
func (b RedactedThinkingBlock) MarshalJSON() ([]byte, error) {
	type plain RedactedThinkingBlock
	return withType("redacted_thinking", plain(b))
}

// MarshalJSON returns the block's wire form.
func (b ToolUseBlock) MarshalJSON() ([]byte, error) {
	type plain ToolUseBlock
	return withType("tool_use", plain(b))
}

// MarshalJSON returns the block's wire form.
func (b ToolResultBlock) MarshalJSON() ([]byte, error) {
	type plain ToolResultBlock
	return withType("tool_result", plain(b))
}

// MarshalJSON returns the block's wire form.
func (b ServerToolUseBlock) MarshalJSON() ([]byte, error) {
	type plain ServerToolUseBlock
	return withType("server_tool_use", plain(b))
}

// MarshalJSON returns the block's wire form.
func (b ServerToolResultBlock) MarshalJSON() ([]byte, error) {
	type plain ServerToolResultBlock
	return withType(b.Type, plain(b))
}

// MarshalJSON returns the block's wire form.
func (b ImageBlock) MarshalJSON() ([]byte, error) {
	type plain ImageBlock
	return withType("image", plain(b))
}

// MarshalJSON returns the block's wire form.
func (b DocumentBlock) MarshalJSON() ([]byte, error) {
	type plain DocumentBlock
	return withType("document", plain(b))
}

// MarshalJSON returns Raw, or a block with only the type when Raw is
// empty.
func (b UnknownBlock) MarshalJSON() ([]byte, error) {
	if len(b.Raw) > 0 {
		return b.Raw, nil
	}
	return withType(b.Type, struct{}{})
}

// withType marshals v, a struct, with a leading "type" field.
func withType(typ string, v any) ([]byte, error) {
	body, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("headless: marshal %s block: %w", typ, err)
	}
	head, err := json.Marshal(typ)
	if err != nil {
		return nil, fmt.Errorf("headless: marshal %s block: %w", typ, err)
	}
	out := make([]byte, 0, len(body)+len(head)+9)
	out = append(out, `{"type":`...)
	out = append(out, head...)
	if len(body) > 2 {
		out = append(out, ',')
	}
	return append(out, body[1:]...), nil
}

// decodeBlocks decodes message content: a string (one text block) or an
// array of blocks. Blocks that do not decode become UnknownBlocks.
func decodeBlocks(raw json.RawMessage) ([]ContentBlock, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	if raw[0] == '"' {
		var s string
		if err := json.Unmarshal(raw, &s); err != nil {
			return nil, fmt.Errorf("headless: decode content: %w", err)
		}
		return []ContentBlock{TextBlock{Text: s}}, nil
	}
	var items []json.RawMessage
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, fmt.Errorf("headless: decode content: %w", err)
	}
	blocks := make([]ContentBlock, 0, len(items))
	for _, item := range items {
		blocks = append(blocks, decodeBlock(item))
	}
	return blocks, nil
}

// decodeBlock decodes one block, falling back to an UnknownBlock.
func decodeBlock(raw json.RawMessage) ContentBlock {
	var head struct {
		Type string `json:"type"`
	}
	_ = json.Unmarshal(raw, &head)
	unknown := UnknownBlock{Type: head.Type, Raw: raw}
	var (
		b   ContentBlock
		err error
	)
	switch head.Type {
	case "text":
		b, err = into[TextBlock](raw)
	case "thinking":
		b, err = into[ThinkingBlock](raw)
	case "redacted_thinking":
		b, err = into[RedactedThinkingBlock](raw)
	case "tool_use":
		b, err = into[ToolUseBlock](raw)
	case "tool_result":
		b, err = into[ToolResultBlock](raw)
	case "server_tool_use":
		b, err = into[ServerToolUseBlock](raw)
	case "image":
		b, err = into[ImageBlock](raw)
	case "document":
		b, err = into[DocumentBlock](raw)
	default:
		if !strings.HasSuffix(head.Type, "_tool_result") {
			return unknown
		}
		var r ServerToolResultBlock
		r, err = into[ServerToolResultBlock](raw)
		r.Type = head.Type
		b = r
	}
	if err != nil {
		return unknown
	}
	return b
}

// into decodes raw into a new T.
func into[T any](raw []byte) (T, error) {
	var v T
	if err := json.Unmarshal(raw, &v); err != nil {
		return v, fmt.Errorf("headless: decode: %w", err)
	}
	return v, nil
}
