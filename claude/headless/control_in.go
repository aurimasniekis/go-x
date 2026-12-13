package headless

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"runtime/debug"
)

// errUnsupportedRequest answers control requests this package does not
// handle.
var errUnsupportedRequest = errors.New("headless: unsupported control request")

// inboundRequest is a control request from the CLI.
type inboundRequest struct {
	RequestID string          `json:"request_id"`
	Request   json.RawMessage `json:"request"`
}

// onControlRequest answers a control request from the CLI in its own
// goroutine.
func (s *Session) onControlRequest(line []byte) {
	var req inboundRequest
	var head struct {
		Subtype string `json:"subtype"`
	}
	if json.Unmarshal(line, &req) != nil || json.Unmarshal(req.Request, &head) != nil || req.RequestID == "" {
		s.log.Debug("headless: bad control request", "line", truncate(line, 200))
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	s.pmu.Lock()
	if s.ended {
		s.pmu.Unlock()
		cancel()
		return
	}
	s.inflight[req.RequestID] = cancel
	s.handlers.Add(1)
	s.pmu.Unlock()
	s.log.Debug("headless: control request from claude", "subtype", head.Subtype, "request_id", req.RequestID)
	go func() {
		defer s.handlers.Done()
		defer cancel()
		resp, err := s.answer(ctx, head.Subtype, req.Request)
		s.pmu.Lock()
		_, live := s.inflight[req.RequestID]
		delete(s.inflight, req.RequestID)
		s.pmu.Unlock()
		if !live || ctx.Err() != nil {
			return // canceled: the CLI expects no reply
		}
		s.reply(ctx, req.RequestID, resp, err)
	}()
}

// onControlCancel cancels the answer to a control request; no reply is
// sent.
func (s *Session) onControlCancel(line []byte) {
	var w struct {
		RequestID string `json:"request_id"`
	}
	if json.Unmarshal(line, &w) != nil {
		return
	}
	s.pmu.Lock()
	cancel, ok := s.inflight[w.RequestID]
	delete(s.inflight, w.RequestID)
	s.pmu.Unlock()
	if ok {
		cancel()
	}
}

// reply sends the answer to a control request.
func (s *Session) reply(ctx context.Context, id string, resp any, err error) {
	var body any
	if err != nil {
		body = map[string]any{"subtype": "error", "request_id": id, "error": err.Error()}
	} else {
		body = map[string]any{"subtype": "success", "request_id": id, "response": resp}
	}
	if werr := s.writeJSON(ctx, map[string]any{"type": "control_response", "response": body}); werr != nil {
		s.log.Debug("headless: control response not sent", "request_id", id, "error", werr)
	}
}

// answer computes the response to a control request from the CLI.
// A panic in a callback is answered as an error, not left to crash the
// host.
func (s *Session) answer(ctx context.Context, subtype string, raw json.RawMessage) (resp any, err error) {
	defer func() {
		if r := recover(); r != nil {
			s.log.Error("headless: callback panicked", "subtype", subtype, "panic", fmt.Sprint(r), "stack", string(debug.Stack()))
			resp, err = nil, callbackPanicError{subtype: subtype, value: r}
		}
	}()
	switch subtype {
	case "can_use_tool":
		return s.answerPermission(ctx, raw)
	case "hook_callback":
		return s.answerHook(ctx, raw)
	case "mcp_message":
		return s.answerMCP(ctx, raw)
	}
	return nil, fmt.Errorf("%w %q", errUnsupportedRequest, subtype)
}

// callbackPanicError is the error a recovered callback panic is answered with.
type callbackPanicError struct {
	subtype string
	value   any
}

func (e callbackPanicError) Error() string {
	return fmt.Sprintf("headless: %s callback panicked: %v", e.subtype, e.value)
}
