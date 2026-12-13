package core

import (
	"bytes"
	"encoding/json"
	"fmt"
	"iter"
)

// EventKind tags a stream [Event].
type EventKind string

// The event kinds. A well-formed stream is: one [EventStart]; for each
// output part, [EventPartStart], zero or more [EventDelta] and one
// [EventPartStop]; [EventUsage] events anywhere; then one [EventStop].
// Failures end the stream with an error instead of a stop event.
const (
	// EventStart opens the stream and carries ResponseID and Model.
	EventStart EventKind = "start"
	// EventPartStart opens the output part at Index; Part holds its
	// initial state (a tool call has its ID and Name, empty Arguments).
	EventPartStart EventKind = "part_start"
	// EventDelta appends Delta to the part at Index: text for
	// text, refusal and reasoning parts, a JSON fragment of the
	// arguments for tool calls, payload for sealed parts.
	EventDelta EventKind = "delta"
	// EventPartStop closes the part at Index.
	EventPartStop EventKind = "part_stop"
	// EventUsage reports usage so far; later reports replace earlier
	// ones category by category (see [Usage.Merge]).
	EventUsage EventKind = "usage"
	// EventStop ends the stream with Stop and optionally StopSequence.
	EventStop EventKind = "stop"
	// EventUnknown carries a provider event this package does not model,
	// in Raw. Consumers may ignore it.
	EventUnknown EventKind = "unknown"
)

// Event is one item of a streamed response. Only the fields named in the
// [EventKind] docs are set for each kind.
type Event struct {
	// Kind selects the meaning.
	Kind EventKind `json:"kind"`
	// Index is the output part index for part and delta events.
	Index int `json:"index,omitempty"`
	// Part is the initial part of an [EventPartStart].
	Part *Part `json:"part,omitempty"`
	// Delta is the fragment of an [EventDelta].
	Delta string `json:"delta,omitempty"`
	// Usage is the usage of an [EventUsage].
	Usage *Usage `json:"usage,omitempty"`
	// Stop is the reason of an [EventStop].
	Stop StopReason `json:"stop,omitempty"`
	// StopSequence is the stop sequence hit, for [StopSequence].
	StopSequence string `json:"stop_sequence,omitempty"`
	// ResponseID and Model are set on [EventStart].
	ResponseID string `json:"response_id,omitempty"`
	Model      string `json:"model,omitempty"`
	// Losses lists losses found while building the request; sent with
	// [EventStart].
	Losses []Loss `json:"losses,omitempty"`
	// RateLimits holds rate-limit headers; sent with [EventStart].
	RateLimits *RateLimits `json:"rate_limits,omitempty"`
	// Raw is the provider's own event, when the adapter keeps it. It is
	// always set for [EventUnknown].
	Raw json.RawMessage `json:"raw,omitempty"`
}

// Collect folds a stream into a [Response]. It stops at the first error and
// returns the response built so far together with that error. A stream
// that ends without an [EventStop] or an error, or that sends a malformed
// event sequence, yields an [*Error] of kind [ErrorKindProtocol] with
// Executed set. Open parts are closed at the stop. Collect stops reading
// as soon as it returns, which cancels the underlying request.
func Collect(seq iter.Seq2[Event, error]) (*Response, error) {
	resp := &Response{Stop: StopUnknown}
	type buf struct {
		args bytes.Buffer
		open bool
	}
	var bufs []*buf
	stopped := false
	fail := func(format string, args ...any) error {
		return &Error{Kind: ErrorKindProtocol, Executed: true, Message: fmt.Sprintf(format, args...)}
	}
	finish := func(i int) {
		b := bufs[i]
		if !b.open {
			return
		}
		b.open = false
		if p := &resp.Parts[i]; p.Kind == PartToolCall && p.ToolCall != nil && b.args.Len() > 0 {
			p.ToolCall.Arguments = append(json.RawMessage(nil), b.args.Bytes()...)
		}
	}
	for ev, err := range seq {
		if err != nil {
			return resp, err
		}
		if stopped {
			return resp, fail("event %q after stop", ev.Kind)
		}
		switch ev.Kind {
		case EventStart:
			resp.ID, resp.Model = ev.ResponseID, ev.Model
			resp.Losses = append(resp.Losses, ev.Losses...)
			if ev.RateLimits != nil {
				resp.RateLimits = ev.RateLimits
			}
		case EventPartStart:
			if ev.Part == nil {
				return resp, fail("part_start without a part")
			}
			if ev.Index != len(resp.Parts) {
				return resp, fail("part_start index %d, want %d", ev.Index, len(resp.Parts))
			}
			p := *ev.Part
			if p.Kind == PartToolCall && p.ToolCall == nil {
				return resp, fail("tool_call part without a ToolCall")
			}
			// Copy every pointer so folding deltas never writes through
			// to the caller's events or to an earlier response.
			if p.ToolCall != nil {
				c := *p.ToolCall
				p.ToolCall = &c
			}
			if p.Reasoning != nil {
				r := *p.Reasoning
				p.Reasoning = &r
			}
			if p.Sealed != nil {
				s := *p.Sealed
				p.Sealed = &s
			}
			if p.Media != nil {
				m := *p.Media
				p.Media = &m
			}
			if p.ToolResult != nil {
				tr := *p.ToolResult
				p.ToolResult = &tr
			}
			b := &buf{open: true}
			if p.Kind == PartToolCall && p.ToolCall != nil {
				b.args.Write(p.ToolCall.Arguments)
				p.ToolCall.Arguments = nil
			}
			resp.Parts = append(resp.Parts, p)
			bufs = append(bufs, b)
		case EventDelta:
			if ev.Index < 0 || ev.Index >= len(resp.Parts) || !bufs[ev.Index].open {
				return resp, fail("delta for part %d which is not open", ev.Index)
			}
			if err := appendDelta(&resp.Parts[ev.Index], &bufs[ev.Index].args, ev.Delta); err != nil {
				return resp, err
			}
		case EventPartStop:
			if ev.Index < 0 || ev.Index >= len(resp.Parts) || !bufs[ev.Index].open {
				return resp, fail("part_stop for part %d which is not open", ev.Index)
			}
			finish(ev.Index)
		case EventUsage:
			if ev.Usage != nil {
				resp.Usage = resp.Usage.Merge(*ev.Usage)
			}
		case EventStop:
			for i := range bufs {
				finish(i)
			}
			resp.Stop, resp.StopSequence = ev.Stop, ev.StopSequence
			if resp.Stop == "" {
				resp.Stop = StopUnknown
			}
			stopped = true
		case EventUnknown:
		default:
			return resp, fail("unknown event kind %q", ev.Kind)
		}
	}
	if !stopped {
		return resp, fail("stream ended without a stop event")
	}
	return resp, nil
}

func appendDelta(p *Part, args *bytes.Buffer, delta string) error {
	switch p.Kind {
	case PartText, PartRefusal:
		p.Text += delta
	case PartReasoning:
		if p.Reasoning == nil {
			p.Reasoning = &ReasoningText{}
		}
		p.Reasoning.Text += delta
	case PartToolCall:
		args.WriteString(delta)
	case PartSealed:
		if p.Sealed == nil {
			p.Sealed = &Sealed{}
		}
		p.Sealed.Data += delta
	case PartImage, PartDocument, PartToolResult:
		return &Error{Kind: ErrorKindProtocol, Executed: true, Message: "delta for a part of kind " + string(p.Kind)}
	}
	return nil
}
