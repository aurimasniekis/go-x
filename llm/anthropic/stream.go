package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"iter"
	"sync/atomic"
	"time"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/llm/core/sse"
)

// Stream sends req as a streaming call and yields the reply as events in
// the order [core.EventKind] documents. A failure before any event (a bad
// request, HTTP 401) is the first and only item; a failure later is the
// last item. A stream cut short is a [core.ErrorKindProtocol] or network
// error with Executed set; a stream idle for [WithIdleTimeout] is a
// timeout. Stopping the iteration early closes the connection.
//
// Content blocks of an unknown type are delivered as a single sealed part
// when the block ends; other unknown events become [core.EventUnknown].
func (c *Client) Stream(ctx context.Context, req *core.Request) iter.Seq2[core.Event, error] {
	return func(yield func(core.Event, error) bool) {
		body, losses, err := c.prepare(ctx, req, true)
		if err != nil {
			yield(core.Event{}, err)
			return
		}
		sctx, cancel := context.WithCancel(ctx)
		defer cancel()
		// The watchdog starts before the request so a server that never
		// sends headers is also cut off after the idle timeout.
		wd := c.watch(sctx, cancel)
		resp, key, err := c.open(sctx, "POST", "/v1/messages", body, true)
		if err != nil {
			if wd != nil && wd.fired.Load() && ctx.Err() == nil {
				err = &core.Error{Kind: core.ErrorKindTimeout, Provider: c.name, Executed: true, Message: "no response received for " + c.idle.String()}
			}
			yield(core.Event{}, err)
			return
		}
		defer func() { _ = resp.Body.Close() }()
		if wd != nil {
			wd.last.Store(c.clk.Now().UnixNano())
		}
		rd := sse.NewReader(&idleReader{r: resp.Body, wd: wd, c: c}, c.maxEvent)
		d := &decoder{c: c, key: key, losses: losses, rl: rateLimits(resp.Header), blocks: map[int]*blockState{}}
		fail := func(err error) {
			var ce *core.Error
			switch {
			case errors.As(err, &ce):
			case wd != nil && wd.fired.Load():
				ce = &core.Error{Kind: core.ErrorKindTimeout, Provider: c.name, Executed: true, Message: "no data received for " + c.idle.String()}
			case ctx.Err() != nil:
				ce = c.ctxError(ctx, ctx.Err(), true)
			case errors.Is(err, sse.ErrEventTooLarge):
				ce = &core.Error{Kind: core.ErrorKindProtocol, Provider: c.name, Executed: true, Message: "stream event too large", Err: err}
			default:
				ce = &core.Error{Kind: core.ErrorKindNetwork, Provider: c.name, Executed: true, Message: "reading the stream failed", Err: scrubbedError(core.Scrub(err.Error(), key))}
			}
			yield(core.Event{}, ce)
		}
		for {
			ev, err := rd.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				fail(err)
				return
			}
			events, err := d.handle(ev.Data)
			for i := range events {
				if !yield(events[i], nil) {
					return
				}
			}
			if err != nil {
				fail(err)
				return
			}
			if d.stopped {
				return
			}
		}
		if wd != nil && wd.fired.Load() {
			fail(io.ErrUnexpectedEOF)
			return
		}
		fail(&core.Error{Kind: core.ErrorKindProtocol, Provider: c.name, Executed: true, Message: "stream ended without a message_stop event"})
	}
}

// watchdog fails a stream that goes silent.
type watchdog struct {
	last  atomic.Int64
	fired atomic.Bool
}

// watch starts the idle watchdog; it returns nil when the timeout is off.
// The goroutine ends with ctx.
func (c *Client) watch(ctx context.Context, cancel context.CancelFunc) *watchdog {
	if c.idle <= 0 {
		return nil
	}
	wd := &watchdog{}
	wd.last.Store(c.clk.Now().UnixNano())
	go func() {
		wait := c.idle
		for {
			select {
			case <-ctx.Done():
				return
			case <-c.clk.After(wait):
			}
			idle := time.Duration(c.clk.Now().UnixNano() - wd.last.Load())
			if idle >= c.idle {
				wd.fired.Store(true)
				cancel()
				return
			}
			wait = c.idle - idle
		}
	}()
	return wd
}

// idleReader records read activity for the watchdog.
type idleReader struct {
	r  io.Reader
	wd *watchdog
	c  *Client
}

func (r *idleReader) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if n > 0 && r.wd != nil && r.c != nil {
		r.wd.last.Store(r.c.clk.Now().UnixNano())
	}
	return n, err //nolint:wrapcheck // io.Reader contract: io.EOF must pass through unwrapped
}

// blockState tracks one content block of the stream.
type blockState struct {
	typ       string
	part      int  // index of the main part, -1 for buffered blocks
	sealed    int  // index of the signature part, -1 if none
	partOpen  bool // main part open
	sealOpen  bool
	raw       json.RawMessage // buffered unknown block
	args      bytes.Buffer    // partial JSON of a buffered tool block
	signature bytes.Buffer
}

// decoder turns Messages API stream events into core events.
type decoder struct {
	c       *Client
	key     string
	losses  []core.Loss
	rl      *core.RateLimits
	started bool
	stopped bool
	next    int
	blocks  map[int]*blockState
	stop    core.StopReason
	stopSeq string
}

type streamEvent struct {
	Type    string               `json:"type"`
	Index   int                  `json:"index"`
	Message *wireMessageResponse `json:"message"`
	Block   json.RawMessage      `json:"content_block"`
	Delta   struct {
		Type         string  `json:"type"`
		Text         string  `json:"text"`
		Thinking     string  `json:"thinking"`
		Signature    string  `json:"signature"`
		PartialJSON  string  `json:"partial_json"`
		StopReason   string  `json:"stop_reason"`
		StopSequence *string `json:"stop_sequence"`
	} `json:"delta"`
	Usage *wireUsage `json:"usage"`
}

func (d *decoder) protocol(msg string) error {
	return &core.Error{Kind: core.ErrorKindProtocol, Provider: d.c.name, Executed: true, Message: msg}
}

func (d *decoder) usageEvent(u *wireUsage) []core.Event {
	if usage, ok := u.usage(); ok {
		return []core.Event{{Kind: core.EventUsage, Usage: &usage}}
	}
	return nil
}

func (d *decoder) newPart(p core.Part) (int, core.Event) {
	i := d.next
	d.next++
	return i, core.Event{Kind: core.EventPartStart, Index: i, Part: &p}
}

// handle decodes one SSE data payload.
func (d *decoder) handle(data string) ([]core.Event, error) {
	var se streamEvent
	if err := json.Unmarshal([]byte(data), &se); err != nil {
		return nil, d.protocol("malformed stream event")
	}
	if se.Type == "error" {
		return nil, d.c.streamEventError([]byte(data), d.key)
	}
	if se.Type == "ping" {
		return nil, nil
	}
	if !d.started && se.Type != "message_start" {
		return nil, d.protocol("stream event " + se.Type + " before message_start")
	}
	switch se.Type {
	case "message_start":
		if d.started || se.Message == nil {
			return nil, d.protocol("unexpected message_start")
		}
		d.started = true
		evs := []core.Event{{Kind: core.EventStart, ResponseID: se.Message.ID, Model: se.Message.Model, Losses: d.losses, RateLimits: d.rl}}
		return append(evs, d.usageEvent(se.Message.Usage)...), nil
	case "content_block_start":
		return d.blockStart(&se)
	case "content_block_delta":
		return d.blockDelta(&se, data)
	case "content_block_stop":
		return d.blockStop(&se)
	case "message_delta":
		d.stop = stopReason(se.Delta.StopReason)
		if se.Delta.StopSequence != nil {
			d.stopSeq = *se.Delta.StopSequence
		}
		return d.usageEvent(se.Usage), nil
	case "message_stop":
		var evs []core.Event
		for i := range d.next {
			// Close anything left open, in index order.
			for _, b := range d.blocks {
				evs = append(evs, closeBlock(b, i)...)
			}
		}
		if d.stop == "" {
			d.stop = core.StopUnknown
		}
		d.stopped = true
		return append(evs, core.Event{Kind: core.EventStop, Stop: d.stop, StopSequence: d.stopSeq}), nil
	}
	return []core.Event{{Kind: core.EventUnknown, Raw: json.RawMessage(data)}}, nil
}

// closeBlock closes the open parts of b whose part index is i.
func closeBlock(b *blockState, i int) []core.Event {
	var evs []core.Event
	if b.partOpen && b.part == i {
		b.partOpen = false
		evs = append(evs, core.Event{Kind: core.EventPartStop, Index: i})
	}
	if b.sealOpen && b.sealed == i {
		b.sealOpen = false
		evs = append(evs, core.Event{Kind: core.EventPartStop, Index: i})
	}
	return evs
}

func (d *decoder) blockStart(se *streamEvent) ([]core.Event, error) {
	if _, dup := d.blocks[se.Index]; dup {
		return nil, d.protocol("content block started twice")
	}
	var cb wireContentBlock
	if err := json.Unmarshal(se.Block, &cb); err != nil {
		return nil, d.protocol("malformed content block")
	}
	b := &blockState{typ: cb.Type, part: -1, sealed: -1}
	d.blocks[se.Index] = b
	var p core.Part
	switch cb.Type {
	case "text":
		p = core.Text(cb.Text)
	case "thinking":
		p = core.Part{Kind: core.PartReasoning, Reasoning: &core.ReasoningText{Text: cb.Thinking}}
		if cb.Signature != "" {
			b.signature.WriteString(cb.Signature)
		}
	case "redacted_thinking":
		p = redactedPart(cb.Data)
	case "tool_use":
		p = core.Part{Kind: core.PartToolCall, ToolCall: &core.ToolCall{ID: cb.ID, Name: cb.Name}}
	default:
		b.raw = append(json.RawMessage(nil), se.Block...)
		return nil, nil
	}
	i, ev := d.newPart(p)
	b.part, b.partOpen = i, true
	return []core.Event{ev}, nil
}

func (d *decoder) blockDelta(se *streamEvent, raw string) ([]core.Event, error) {
	b := d.blocks[se.Index]
	if b == nil {
		return nil, d.protocol("delta for a content block that was not started")
	}
	unknown := []core.Event{{Kind: core.EventUnknown, Raw: json.RawMessage(raw)}}
	if b.raw != nil {
		if se.Delta.Type == "input_json_delta" {
			b.args.WriteString(se.Delta.PartialJSON)
			return nil, nil
		}
		return unknown, nil
	}
	switch se.Delta.Type {
	case "text_delta":
		if b.typ == "text" && b.partOpen {
			return []core.Event{{Kind: core.EventDelta, Index: b.part, Delta: se.Delta.Text}}, nil
		}
	case "thinking_delta":
		if b.typ == "thinking" && b.partOpen {
			return []core.Event{{Kind: core.EventDelta, Index: b.part, Delta: se.Delta.Thinking}}, nil
		}
	case "input_json_delta":
		if b.typ == "tool_use" && b.partOpen {
			return []core.Event{{Kind: core.EventDelta, Index: b.part, Delta: se.Delta.PartialJSON}}, nil
		}
	case "signature_delta":
		if b.typ == "thinking" {
			var evs []core.Event
			if b.sealed < 0 {
				// The signature follows the reasoning text: close the
				// reasoning part and open a sealed one.
				evs = append(evs, closeBlock(b, b.part)...)
				i, ev := d.newPart(core.Part{Kind: core.PartSealed, Sealed: &core.Sealed{Family: family, Type: sealedSignature}})
				b.sealed, b.sealOpen = i, true
				evs = append(evs, ev)
			}
			return append(evs, core.Event{Kind: core.EventDelta, Index: b.sealed, Delta: se.Delta.Signature}), nil
		}
	}
	return unknown, nil
}

func (d *decoder) blockStop(se *streamEvent) ([]core.Event, error) {
	b := d.blocks[se.Index]
	if b == nil {
		return nil, d.protocol("stop for a content block that was not started")
	}
	if b.raw != nil {
		raw := b.raw
		b.raw = nil
		if b.args.Len() > 0 && json.Valid(b.args.Bytes()) {
			var m map[string]json.RawMessage
			if json.Unmarshal(raw, &m) == nil {
				m["input"] = append(json.RawMessage(nil), b.args.Bytes()...)
				if merged, err := json.Marshal(m); err == nil {
					raw = merged
				}
			}
		}
		i, ev := d.newPart(rawBlockPart(b.typ, raw))
		return []core.Event{ev, {Kind: core.EventPartStop, Index: i}}, nil
	}
	var evs []core.Event
	if b.typ == "thinking" && b.sealed < 0 && b.signature.Len() > 0 {
		// The signature arrived with the block start.
		evs = append(evs, closeBlock(b, b.part)...)
		i, ev := d.newPart(signaturePart(b.signature.String()))
		evs = append(evs, ev, core.Event{Kind: core.EventPartStop, Index: i})
		return evs, nil
	}
	evs = append(evs, closeBlock(b, b.part)...)
	if b.sealed >= 0 {
		evs = append(evs, closeBlock(b, b.sealed)...)
	}
	return evs, nil
}
