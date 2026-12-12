package headlesstest

import "encoding/json"

// SessionID is the session ID of the messages that [Init], [Assistant],
// [Result] and [ErrorResult] build.
const SessionID = "11111111-2222-4333-8444-555555555555"

// line marshals a message of session SessionID.
func line(m map[string]any) string {
	return lineFor(SessionID, m)
}

// lineFor marshals a message of session id.
func lineFor(id string, m map[string]any) string {
	m["session_id"] = id
	data, err := json.Marshal(m)
	if err != nil {
		panic(err) // the maps above hold only strings, numbers and maps
	}
	return string(data)
}

// Init returns a system init message for sessionID, from CLI
// [DefaultVersion] with model "claude-test".
func Init(sessionID string) string {
	return lineFor(sessionID, map[string]any{
		"type": "system", "subtype": "init", "cwd": "/work", "tools": []string{"Read"},
		"mcp_servers": []any{}, "model": "claude-test", "permissionMode": "default",
		"claude_code_version": "2.1.346", "capabilities": []string{"interrupt_receipt_v1"},
		"uuid": "00000000-0000-4000-8000-00000000000a",
	})
}

// Assistant returns an assistant message with one text block.
func Assistant(text string) string {
	return line(map[string]any{
		"type": "assistant", "parent_tool_use_id": nil, "uuid": "00000000-0000-4000-8000-00000000000b",
		"message": map[string]any{
			"id": "msg_test", "type": "message", "role": "assistant", "model": "claude-test",
			"content":     []any{map[string]any{"type": "text", "text": text}},
			"stop_reason": "end_turn", "usage": map[string]any{"input_tokens": 10, "output_tokens": 5},
		},
	})
}

// Result returns a successful result message with text, costing $0.001.
func Result(text string) string {
	return line(map[string]any{
		"type": "result", "subtype": "success", "is_error": false, "result": text,
		"duration_ms": 100, "duration_api_ms": 80, "num_turns": 1, "stop_reason": "end_turn",
		"total_cost_usd": 0.001, "usage": map[string]any{"input_tokens": 10, "output_tokens": 5},
		"permission_denials": []any{}, "uuid": "00000000-0000-4000-8000-00000000000c",
	})
}

// ErrorResult returns an error result message with subtype, such as
// "error_max_turns", and errors.
func ErrorResult(subtype string, errors ...string) string {
	return line(map[string]any{
		"type": "result", "subtype": subtype, "is_error": true,
		"duration_ms": 100, "duration_api_ms": 80, "num_turns": 1,
		"total_cost_usd": 0.001, "usage": map[string]any{"input_tokens": 10, "output_tokens": 5},
		"permission_denials": []any{}, "errors": errors, "uuid": "00000000-0000-4000-8000-00000000000d",
	})
}
