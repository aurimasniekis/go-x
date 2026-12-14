package mcpserver

import (
	"bytes"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"strconv"
	"strings"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Error codes of the tool errors the server makes itself. Errors the API
// returns keep the API's own code.
const (
	// CodeInvalidArguments: the arguments do not match the input schema or
	// cannot be mapped to a request.
	CodeInvalidArguments = "invalid_arguments"
	// CodeRateLimited: the [Limiter] refused the call; details carry
	// retry_after in seconds.
	CodeRateLimited = "rate_limited"
	// CodeUnavailable: the API request did not complete.
	CodeUnavailable = "unavailable"
	// CodeTooLarge: a read succeeded but its answer was too large to
	// return.
	CodeTooLarge = "too_large"
	// CodeApprovalRequired: the [Approver] held the call, or the tool
	// needs approval and the server has no approver; details come from the
	// [Approval].
	CodeApprovalRequired = "approval_required"
	// CodeApprovalRefused: the [Approver] refused the call.
	CodeApprovalRefused = "approval_refused"
)

// ErrorResult returns a tool error: isError set, the structured content
// {"error":{"code":code,"message":message,...details}} and the same JSON as
// text. The model sees it and can correct its call; it is never a protocol
// error. details may be nil; its keys are added beside code and message
// and cannot replace them.
func ErrorResult(code, message string, details map[string]any) *mcp.CallToolResult {
	e := make(map[string]any, len(details)+2)
	maps.Copy(e, details)
	e["code"], e["message"] = code, message
	body := map[string]any{"error": e}
	text, err := json.Marshal(body)
	if err != nil { // a detail that cannot be marshaled
		body = map[string]any{"error": map[string]any{"code": code, "message": message}}
		text, _ = json.Marshal(body)
	}
	return &mcp.CallToolResult{
		IsError:           true,
		Content:           []mcp.Content{&mcp.TextContent{Text: string(text)}},
		StructuredContent: body,
	}
}

// result turns an API answer into a tool result.
func (s *Server) result(t *Tool, r Response) *mcp.CallToolResult {
	failed := r.Status < 200 || r.Status > 299
	if failed && s.c.errorMapper != nil {
		if res := s.c.errorMapper(*t, r); res != nil {
			return res
		}
	}
	if s.c.shape == ShapeEnvelope {
		return envelope(r)
	}
	if failed {
		return apiError(r)
	}
	if r.Truncated {
		if tr, _ := s.c.traitsOf(t.Class); tr.ReadOnly {
			return ErrorResult(CodeTooLarge, "the answer is too large to return; narrow the request (filters, a smaller page)",
				map[string]any{"status": r.Status})
		}
		msg := fmt.Sprintf("Done (HTTP %d). The answer was too large to return", r.Status)
		if loc := r.Header.Get("Location"); loc != "" {
			msg += "; the resource is at " + loc
		}
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: msg + "."}}}
	}
	body := bytes.TrimSpace(r.Body)
	if len(body) == 0 {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: fmt.Sprintf("Done (HTTP %d, no content).", r.Status)}}}
	}
	res := &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: string(body)}}}
	if body[0] == '{' && json.Valid(body) {
		res.StructuredContent = json.RawMessage(body)
	}
	return res
}

// envelope is the [ShapeEnvelope] result of r.
func envelope(r Response) *mcp.CallToolResult {
	env := map[string]any{"status": r.Status, "truncated": r.Truncated}
	for key, header := range map[string]string{"etag": "ETag", "location": "Location", "request_id": "X-Request-Id"} {
		if v := r.Header.Get(header); v != "" {
			env[key] = v
		}
	}
	if body := bytes.TrimSpace(r.Body); len(body) > 0 {
		if json.Valid(body) {
			env["body"] = json.RawMessage(body)
		} else {
			env["body"] = string(body)
		}
	}
	text, _ := json.Marshal(env)
	return &mcp.CallToolResult{
		IsError:           r.Status < 200 || r.Status > 299,
		Content:           []mcp.Content{&mcp.TextContent{Text: string(text)}},
		StructuredContent: env,
	}
}

// statusCode names an error status whose answer has no code.
func statusCode(status int) string {
	switch status {
	case http.StatusBadRequest:
		return "bad_request"
	case http.StatusUnauthorized:
		return "unauthenticated"
	case http.StatusForbidden:
		return "forbidden"
	case http.StatusNotFound:
		return "not_found"
	case http.StatusMethodNotAllowed:
		return "method_not_allowed"
	case http.StatusConflict:
		return "conflict"
	case http.StatusGone:
		return "gone"
	case http.StatusPreconditionFailed:
		return "precondition_failed"
	case http.StatusRequestEntityTooLarge:
		return "too_large"
	case http.StatusUnprocessableEntity:
		return "invalid"
	case http.StatusPreconditionRequired:
		return "precondition_required"
	case http.StatusTooManyRequests:
		return "rate_limited"
	case http.StatusServiceUnavailable:
		return "unavailable"
	}
	return "http_" + strconv.Itoa(status)
}

// apiError reads an API error answer: RFC 9457 problem details,
// {"error":{"code","message"}} or {"code","message"}.
func apiError(r Response) *mcp.CallToolResult {
	code, msg := statusCode(r.Status), ""
	details := map[string]any{"status": r.Status}
	var body map[string]json.RawMessage
	if json.Unmarshal(bytes.TrimSpace(r.Body), &body) == nil && body != nil {
		fields := body
		if inner, ok := body["error"]; ok {
			var m map[string]json.RawMessage
			if json.Unmarshal(inner, &m) == nil && m != nil {
				fields = m
			}
		}
		if c := str(fields["code"]); c != "" {
			code = c
		}
		msg = firstOf(str(fields["message"]), str(fields["detail"]), str(fields["title"]))
		details["details"] = json.RawMessage(bytes.TrimSpace(r.Body))
	}
	if msg == "" {
		msg = http.StatusText(r.Status)
		if msg == "" {
			msg = "HTTP " + strconv.Itoa(r.Status)
		}
	}
	if ra := r.Header.Get("Retry-After"); ra != "" {
		if n, err := strconv.Atoi(strings.TrimSpace(ra)); err == nil && n >= 0 {
			details["retry_after"] = n
			msg += fmt.Sprintf(" (retry after %d seconds)", n)
		}
	}
	return ErrorResult(code, msg, details)
}

// str returns v if it is a JSON string.
func str(v json.RawMessage) string {
	var s string
	if json.Unmarshal(v, &s) != nil {
		return ""
	}
	return s
}

func firstOf(s ...string) string {
	for _, v := range s {
		if v != "" {
			return v
		}
	}
	return ""
}
