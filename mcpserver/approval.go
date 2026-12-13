package mcpserver

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// Verdict is an [Approver]'s decision about one call.
type Verdict int

// The verdicts.
const (
	// ApprovalAllow lets the call run. It is the zero Verdict.
	ApprovalAllow Verdict = iota
	// ApprovalRefuse refuses the call for good: the model gets an
	// "approval_refused" tool error.
	ApprovalRefuse
	// ApprovalHold holds the call: it does not run now, and the model gets
	// an "approval_required" tool error whose details can say how the
	// approval is given (a request id, a URL) so the model can retry once
	// a person has decided.
	ApprovalHold
)

// ApprovalRequest describes a call that needs approval. It is read-only:
// do not modify its fields.
type ApprovalRequest struct {
	// Tool is the tool being called.
	Tool Tool
	// Arguments are the call's arguments as the client sent them; they
	// already match the tool's input schema.
	Arguments json.RawMessage
	// Request is the MCP request, for the session and the HTTP request's
	// headers and token (see its GetExtra).
	Request *mcp.CallToolRequest
}

// Approval is an [Approver]'s answer.
type Approval struct {
	// Verdict decides the call; the zero value allows it.
	Verdict Verdict
	// Message is told to the model when the call is refused or held; empty
	// uses a generic text.
	Message string
	// Details are added beside the code and message of the tool error; use
	// them for a request id or a URL. They are shown to the model.
	Details map[string]any
}

// Approver decides whether a call of a tool with [Tool].ApprovalRequired
// may run. It is consulted after the arguments are validated and before
// the API is called, never for other tools. It runs on the call's
// goroutine, so it should return quickly (hold a call rather than block on
// a person), and it may be called concurrently. A panic is recovered, logged
// and refuses the call. On an error (a failed lookup, a canceled context)
// return ApprovalRefuse or ApprovalHold: the zero Approval allows the call.
type Approver func(ctx context.Context, r ApprovalRequest) Approval

// consult calls the approver and contains a panic: the call is refused
// (ok is false) and the panic is logged, so one faulty approver cannot
// take the process down.
func (s *Server) consult(ctx context.Context, r ApprovalRequest) (a Approval, ok bool) {
	defer func() {
		if p := recover(); p != nil {
			if s.c.logger != nil {
				s.c.logger.ErrorContext(ctx, "mcpserver: approver panicked; the call is refused", "tool", r.Tool.Name, "panic", fmt.Sprint(p))
			}
			a, ok = Approval{}, false
		}
	}()
	return s.c.approver(ctx, r), true
}

// approve consults the approver for b. It returns the tool result that
// ends the call, or nil when the call may run.
func (s *Server) approve(ctx context.Context, b *boundTool, req *mcp.CallToolRequest, raw json.RawMessage, info *CallInfo) *mcp.CallToolResult {
	if !b.ApprovalRequired {
		return nil
	}
	if s.c.approver == nil {
		info.Outcome = OutcomeRefused
		return ErrorResult(CodeApprovalRequired, "this tool needs approval and the server has no approver, so it cannot run", nil)
	}
	a, ok := s.consult(ctx, ApprovalRequest{Tool: b.Tool, Arguments: raw, Request: req})
	if !ok {
		info.Outcome = OutcomeRefused
		return ErrorResult(CodeApprovalRefused, "this call was refused", nil)
	}
	switch a.Verdict {
	case ApprovalAllow:
		return nil
	case ApprovalRefuse:
		// Handled below, with the unknown verdicts: a verdict this code
		// does not know refuses the call.
	case ApprovalHold:
		info.Outcome = OutcomeHeld
		msg := a.Message
		if msg == "" {
			msg = "this call needs approval and has not run; ask for approval and call again once it is given"
		}
		return ErrorResult(CodeApprovalRequired, msg, a.Details)
	}
	info.Outcome = OutcomeRefused
	msg := a.Message
	if msg == "" {
		msg = "this call was refused"
	}
	return ErrorResult(CodeApprovalRefused, msg, a.Details)
}
