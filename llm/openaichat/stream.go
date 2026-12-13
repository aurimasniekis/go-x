package openaichat

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"net/http"
	"strings"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/core/sse"
)

// streamChunk is one "data:" payload of a chat completion stream.
type streamChunk struct {
	ID      string          `json:"id"`
	Model   string          `json:"model"`
	Choices []wireChoice    `json:"choices"`
	Usage   *wireUsage      `json:"usage"`
	Error   json.RawMessage `json:"error"`
}

// toolSlot tracks one streamed tool call.
type toolSlot struct {
	part int
	id   string
}

// streamState folds chunks into core events.
type streamState struct {
	started bool
	parts   int // parts opened so far
	// content is the open text, reasoning or refusal part, or -1.
	content     int
	contentKind core.PartKind
	tools       map[int]*toolSlot
	lastTool    *toolSlot
	nTools      int   // tool calls opened so far, numbering synthetic ids
	open        []int // every open part, in order
	finish      string
	hasFinish   bool
	hasTools    bool
	hasRefusal  bool
}

func (s *streamState) openPart(p core.Part, evs *[]core.Event) int {
	i := s.parts
	s.parts++
	s.open = append(s.open, i)
	*evs = append(*evs, core.Event{Kind: core.EventPartStart, Index: i, Part: &p})
	return i
}

func (s *streamState) closePart(i int, evs *[]core.Event) {
	for k, o := range s.open {
		if o == i {
			s.open = append(s.open[:k], s.open[k+1:]...)
			*evs = append(*evs, core.Event{Kind: core.EventPartStop, Index: i})
			return
		}
	}
}

func (s *streamState) closeContent(evs *[]core.Event) {
	if s.content >= 0 {
		s.closePart(s.content, evs)
		s.content = -1
	}
}

// content appends delta to the open part of the given kind, opening one
// (and closing a part of another kind) when needed.
func (s *streamState) text(kind core.PartKind, delta string, evs *[]core.Event) {
	if delta == "" {
		return
	}
	if s.content < 0 || s.contentKind != kind {
		s.closeContent(evs)
		p := core.Part{Kind: kind}
		if kind == core.PartReasoning {
			p.Reasoning = &core.ReasoningText{}
		}
		s.content, s.contentKind = s.openPart(p, evs), kind
	}
	*evs = append(*evs, core.Event{Kind: core.EventDelta, Index: s.content, Delta: delta})
}

// toolCall routes one streamed tool call fragment.
func (s *streamState) toolCall(tc *wireToolCall, evs *[]core.Event) error {
	var slot *toolSlot
	switch {
	case tc.Index != nil:
		slot = s.tools[*tc.Index]
		if slot != nil && tc.ID != "" && slot.id != "" && tc.ID != slot.id {
			slot = nil // the same index now carries a different call
		}
	case tc.Function.Name != "" && (tc.ID == "" || s.lastTool == nil || tc.ID != s.lastTool.id):
		// Without an index a named fragment starts a whole new call.
	case tc.ID != "" && s.lastTool != nil && tc.ID != s.lastTool.id:
		// A different id starts a new call.
	default:
		slot = s.lastTool
	}
	if slot == nil {
		if tc.ID == "" && tc.Function.Name == "" {
			return &core.Error{Kind: core.ErrorKindProtocol, Executed: true, Message: "tool call fragment without a start"}
		}
		s.closeContent(evs)
		id := tc.ID
		if id == "" {
			id = fmt.Sprintf("call_%d", s.nTools)
		}
		s.nTools++
		slot = &toolSlot{id: id}
		slot.part = s.openPart(core.ToolCallPart(id, tc.Function.Name, nil), evs)
		if tc.Index != nil {
			if s.tools == nil {
				s.tools = map[int]*toolSlot{}
			}
			s.tools[*tc.Index] = slot
		}
		s.hasTools = true
	}
	s.lastTool = slot
	if tc.Function.Arguments != "" {
		*evs = append(*evs, core.Event{Kind: core.EventDelta, Index: slot.part, Delta: tc.Function.Arguments})
	}
	return nil
}

// knownDeltaKey reports whether the adapter models a delta key.
func knownDeltaKey(k string) bool {
	switch k {
	case "role", "content", "reasoning_content", "reasoning", "refusal", "tool_calls", "function_call":
		return true
	}
	return false
}

// chunk folds one payload into events. Raw is attached to the first event.
func (c *Client) chunk(s *streamState, data []byte, key string, first *chunkContext) ([]core.Event, error) {
	var ch streamChunk
	if err := json.Unmarshal(data, &ch); err != nil {
		return nil, &core.Error{
			Kind: core.ErrorKindProtocol, Provider: c.Name(), Executed: true,
			Message: "a stream chunk is not valid JSON", Err: err,
		}
	}
	if len(ch.Error) > 0 && string(ch.Error) != "null" {
		return nil, c.bodyError(data, key)
	}
	var evs []core.Event
	if !s.started {
		s.started = true
		evs = append(evs, core.Event{
			Kind: core.EventStart, ResponseID: ch.ID, Model: ch.Model,
			Losses: first.losses, RateLimits: first.limits,
		})
	}
	unknown := false
	for i := range ch.Choices {
		choice := &ch.Choices[i]
		if choice.Index != 0 {
			continue
		}
		d := &choice.Delta
		s.text(core.PartReasoning, d.thought(), &evs)
		s.text(core.PartText, d.text(), &evs)
		if d.Refusal != "" {
			s.hasRefusal = true
			s.text(core.PartRefusal, d.Refusal, &evs)
		}
		for j := range d.ToolCalls {
			if err := s.toolCall(&d.ToolCalls[j], &evs); err != nil {
				return evs, c.stamp(err)
			}
		}
		if choice.FinishReason != nil && *choice.FinishReason != "" {
			s.finish, s.hasFinish = *choice.FinishReason, true
			s.closeAll(&evs)
		}
		unknown = hasUnknownKeys(data)
	}
	if u := ch.Usage.usage(); u != (core.Usage{}) {
		evs = append(evs, core.Event{Kind: core.EventUsage, Usage: &u})
	}
	raw := json.RawMessage(data)
	if len(evs) == 0 || (len(evs) == 1 && evs[0].Kind == core.EventStart) {
		if unknown || (len(ch.Choices) == 0 && ch.Usage == nil) {
			evs = append(evs, core.Event{Kind: core.EventUnknown, Raw: raw})
			return evs, nil
		}
	}
	if len(evs) > 0 {
		evs[0].Raw = raw
	}
	if unknown {
		evs = append(evs, core.Event{Kind: core.EventUnknown, Raw: raw})
	}
	return evs, nil
}

// closeAll closes every open part.
func (s *streamState) closeAll(evs *[]core.Event) {
	for len(s.open) > 0 {
		s.closePart(s.open[0], evs)
	}
	s.content = -1
}

// hasUnknownKeys reports whether the index 0 choice's delta has a key this
// adapter does not model.
func hasUnknownKeys(data []byte) bool {
	var v struct {
		Choices []struct {
			Index int                        `json:"index"`
			Delta map[string]json.RawMessage `json:"delta"`
		} `json:"choices"`
	}
	if json.Unmarshal(data, &v) != nil || len(v.Choices) == 0 {
		return false
	}
	for _, ch := range v.Choices {
		if ch.Index != 0 {
			continue
		}
		for k := range ch.Delta {
			if !knownDeltaKey(k) {
				return true
			}
		}
	}
	return false
}

type chunkContext struct {
	losses []core.Loss
	limits *core.RateLimits
}

// Stream sends req and yields the reply as events in the order documented
// on [core.EventKind]. Content arrives as text, reasoning and refusal
// parts and tool calls (arguments as JSON fragments); a chunk the adapter
// does not understand becomes [core.EventUnknown], and the first event of
// each chunk carries the chunk in [core.Event.Raw]. The start event
// carries the request's losses and the rate-limit headers.
//
// Failures before the first event (an invalid request, an HTTP error) are
// yielded as the first item. Breaking out of the loop closes the
// connection. It is safe for concurrent use.
func (c *Client) Stream(ctx context.Context, req *core.Request) iter.Seq2[core.Event, error] {
	return func(yield func(core.Event, error) bool) {
		fail := func(err error) { yield(core.Event{}, err) }
		if err := req.Validate(); err != nil {
			fail(c.stamp(err))
			return
		}
		body, losses, err := c.buildBody(req, true)
		if err != nil {
			fail(c.stamp(err))
			return
		}
		ctx, cancel := context.WithCancel(ctx)
		defer cancel()
		c.debug(ctx, "openaichat stream", slogModel(req.Model))
		resp, key, err := c.roundTrip(ctx, http.MethodPost, "/chat/completions", body, "text/event-stream")
		if err != nil {
			fail(err)
			return
		}
		defer closeBody(resp)
		if strings.Contains(resp.Header.Get("Content-Type"), "application/json") {
			fail(c.jsonInsteadOfStream(resp, key))
			return
		}
		first := &chunkContext{losses: losses, limits: c.rateLimits(resp.Header)}
		s := &streamState{content: -1}
		done := false
		for ev, err := range sse.Events(resp.Body, c.maxEvent) {
			if err != nil {
				fail(c.readError(ctx, err, key))
				return
			}
			data := strings.TrimSpace(ev.Data)
			if data == "[DONE]" {
				done = true
				break
			}
			if data == "" {
				continue
			}
			evs, err := c.chunk(s, []byte(data), key, first)
			for i := range evs {
				if !yield(evs[i], nil) {
					return
				}
			}
			if err != nil {
				fail(err)
				return
			}
		}
		if err := ctx.Err(); err != nil {
			fail(c.transportError(ctx, err, key))
			return
		}
		if !s.started || (!done && !s.hasFinish) {
			fail(&core.Error{
				Kind: core.ErrorKindProtocol, Provider: c.Name(), Executed: true,
				Message: "the stream ended before the reply was complete",
			})
			return
		}
		var tail []core.Event
		s.closeAll(&tail)
		tail = append(tail, core.Event{Kind: core.EventStop, Stop: stopFor(s.finish, s.hasTools, s.hasRefusal)})
		for i := range tail {
			if !yield(tail[i], nil) {
				return
			}
		}
	}
}

// jsonInsteadOfStream handles a server that answered a stream request with
// a JSON body: normally an error sent with status 200.
func (c *Client) jsonInsteadOfStream(resp *http.Response, key string) error {
	data, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBody))
	if _, _, _, ok := parseError(data); ok {
		return c.bodyError(data, key)
	}
	return &core.Error{
		Kind: core.ErrorKindProtocol, Provider: c.Name(), Executed: true,
		Message: "the server answered a stream request with a JSON body",
	}
}

// readError classifies a failure while reading the stream body.
func (c *Client) readError(ctx context.Context, err error, key string) error {
	if errors.Is(err, sse.ErrEventTooLarge) {
		return &core.Error{
			Kind: core.ErrorKindProtocol, Provider: c.Name(), Executed: true,
			Message: "a stream event is larger than the limit (see WithMaxEventSize)", Err: err,
		}
	}
	return c.transportError(ctx, err, key)
}
