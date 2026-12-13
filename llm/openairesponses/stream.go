package openairesponses

import (
	"encoding/json"
	"strconv"

	"github.com/aurimasniekis/go-x/llm/core"
	"github.com/aurimasniekis/go-x/redact"
)

// wireEvent is the union of the fields of the stream events this adapter
// reads. Delta is kept raw because some event kinds send non-strings.
type wireEvent struct {
	Type         string          `json:"type"`
	Response     json.RawMessage `json:"response"`
	Item         json.RawMessage `json:"item"`
	Part         json.RawMessage `json:"part"`
	OutputIndex  int             `json:"output_index"`
	ContentIndex int             `json:"content_index"`
	SummaryIndex int             `json:"summary_index"`
	Delta        json.RawMessage `json:"delta"`
	Code         flexString      `json:"code"`
	Message      flexString      `json:"message"`
}

func (e *wireEvent) delta() string {
	var s string
	if json.Unmarshal(e.Delta, &s) == nil {
		return s
	}
	return ""
}

// translator converts the stream events of one reply into neutral events.
// It is used by one goroutine.
type translator struct {
	c       *Client
	key     redact.Secret[string]
	losses  []core.Loss
	rate    *core.RateLimits
	started bool
	done    bool
	next    int
	open    map[string]int // part key -> part index
	order   []string       // open part keys, oldest first
	calls   map[int]*callState
	seen    map[int]bool // output indices whose content parts were streamed
	fl      flags
}

type callState struct {
	key     string
	hadArgs bool
}

func newTranslator(c *Client, key string, losses []core.Loss, rate *core.RateLimits) *translator {
	return &translator{c: c, key: redact.NewSecret(key), losses: losses, rate: rate, open: map[string]int{}, calls: map[int]*callState{}, seen: map[int]bool{}}
}

func partKey(kind string, out, idx int) string {
	return kind + "/" + strconv.Itoa(out) + "/" + strconv.Itoa(idx)
}

// feed handles one stream event (the data of one SSE event). It returns the
// events to yield, a terminal error, and whether the stream is complete.
func (t *translator) feed(data []byte) (events []core.Event, done bool, terr error) {
	var ev wireEvent
	if err := json.Unmarshal(data, &ev); err != nil {
		return nil, false, &core.Error{
			Kind: core.ErrorKindProtocol, Provider: t.c.name, Executed: true,
			Message: "stream event is not valid JSON", Err: scrubbed{err: err, key: t.key},
		}
	}
	if t.done {
		return nil, true, nil
	}
	switch ev.Type {
	case "response.created", "response.queued":
		var w wireResponse
		_ = json.Unmarshal(ev.Response, &w)
		return t.start(w.ID, w.Model), false, nil
	case "response.in_progress", "response.output_text.done", "response.refusal.done",
		"response.function_call_arguments.done", "response.reasoning_summary_text.done":
		return nil, false, nil
	case "response.output_item.added":
		return t.itemAdded(&ev), false, nil
	case "response.output_item.done":
		return t.itemDone(&ev), false, nil
	case "response.content_part.added":
		var p struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(ev.Part, &p)
		switch p.Type {
		case "output_text":
			return t.openPart(partKey("c", ev.OutputIndex, ev.ContentIndex), core.Text("")), false, nil
		case "refusal":
			return t.openPart(partKey("c", ev.OutputIndex, ev.ContentIndex), core.Part{Kind: core.PartRefusal}), false, nil
		}
		return t.unknown(data), false, nil
	case "response.output_text.delta", "response.refusal.delta":
		kind := core.Text("")
		if ev.Type == "response.refusal.delta" {
			kind = core.Part{Kind: core.PartRefusal}
		}
		return t.deltaTo(partKey("c", ev.OutputIndex, ev.ContentIndex), kind, ev.delta()), false, nil
	case "response.content_part.done":
		return t.closePart(partKey("c", ev.OutputIndex, ev.ContentIndex)), false, nil
	case "response.function_call_arguments.delta":
		return t.argsDelta(ev.OutputIndex, ev.delta()), false, nil
	case "response.reasoning_summary_part.added":
		return t.openPart(partKey("s", ev.OutputIndex, ev.SummaryIndex), summaryPart()), false, nil
	case "response.reasoning_summary_text.delta":
		return t.deltaTo(partKey("s", ev.OutputIndex, ev.SummaryIndex), summaryPart(), ev.delta()), false, nil
	case "response.reasoning_summary_part.done":
		return t.closePart(partKey("s", ev.OutputIndex, ev.SummaryIndex)), false, nil
	case "response.reasoning_text.delta":
		return t.deltaTo(partKey("r", ev.OutputIndex, ev.ContentIndex), core.Part{Kind: core.PartReasoning, Reasoning: &core.ReasoningText{}}, ev.delta()), false, nil
	case "response.reasoning_text.done":
		return t.closePart(partKey("r", ev.OutputIndex, ev.ContentIndex)), false, nil
	case "response.completed", "response.incomplete":
		return t.finish(&ev)
	case "response.failed":
		var w wireResponse
		_ = json.Unmarshal(ev.Response, &w)
		t.done = true
		return nil, false, t.c.failedError(t.key.Reveal(), w.Error)
	case "error":
		t.done = true
		return nil, false, t.c.failedError(t.key.Reveal(), &wireError{Code: ev.Code, Message: ev.Message})
	}
	return t.unknown(data), false, nil
}

func summaryPart() core.Part {
	return core.Part{Kind: core.PartReasoning, Reasoning: &core.ReasoningText{Summary: true}}
}

func (t *translator) unknown(data []byte) []core.Event {
	evs := t.ensureStart()
	return append(evs, core.Event{Kind: core.EventUnknown, Raw: append(json.RawMessage(nil), data...)})
}

func (t *translator) ensureStart() []core.Event {
	if t.started {
		return nil
	}
	return t.start("", "")
}

func (t *translator) start(id, model string) []core.Event {
	if t.started {
		return nil
	}
	t.started = true
	return []core.Event{{Kind: core.EventStart, ResponseID: id, Model: model, Losses: t.losses, RateLimits: t.rate}}
}

// openPart starts a part under key unless it is already open.
func (t *translator) openPart(key string, p core.Part) []core.Event {
	evs := t.ensureStart()
	if _, ok := t.open[key]; ok {
		return evs
	}
	if len(key) > 2 && key[0] == 'c' {
		t.seen[keyOutput(key)] = true
	}
	idx := t.next
	t.next++
	t.open[key] = idx
	t.order = append(t.order, key)
	return append(evs, core.Event{Kind: core.EventPartStart, Index: idx, Part: &p})
}

// deltaTo appends text to the part under key, opening it first if needed.
func (t *translator) deltaTo(key string, p core.Part, text string) []core.Event {
	evs := t.openPart(key, p)
	if text == "" {
		return evs
	}
	return append(evs, core.Event{Kind: core.EventDelta, Index: t.open[key], Delta: text})
}

func (t *translator) closePart(key string) []core.Event {
	idx, ok := t.open[key]
	if !ok {
		return nil
	}
	delete(t.open, key)
	for i, k := range t.order {
		if k == key {
			t.order = append(t.order[:i], t.order[i+1:]...)
			break
		}
	}
	return []core.Event{{Kind: core.EventPartStop, Index: idx}}
}

func (t *translator) closeAll() []core.Event {
	var evs []core.Event
	for len(t.order) > 0 {
		evs = append(evs, t.closePart(t.order[0])...)
	}
	return evs
}

func (t *translator) itemAdded(ev *wireEvent) []core.Event {
	var it wireItem
	if json.Unmarshal(ev.Item, &it) != nil || it.Type != "function_call" {
		return t.ensureStart()
	}
	return t.openCall(ev.OutputIndex, &it)
}

func (t *translator) openCall(out int, it *wireItem) []core.Event {
	if _, ok := t.calls[out]; ok {
		return nil
	}
	call := it.toolCall()
	call.Arguments = nil
	key := partKey("f", out, 0)
	t.calls[out] = &callState{key: key}
	t.fl.call = true
	return t.openPart(key, core.Part{Kind: core.PartToolCall, ToolCall: &call})
}

func (t *translator) argsDelta(out int, delta string) []core.Event {
	st, ok := t.calls[out]
	if !ok {
		// Arguments for a call whose item we never saw: open it blank.
		evs := t.openCall(out, &wireItem{Type: "function_call"})
		return append(evs, t.argsDelta(out, delta)...)
	}
	if delta == "" {
		return nil
	}
	st.hadArgs = true
	return []core.Event{{Kind: core.EventDelta, Index: t.open[st.key], Delta: delta}}
}

func (t *translator) itemDone(ev *wireEvent) []core.Event {
	var it wireItem
	if err := json.Unmarshal(ev.Item, &it); err != nil {
		return t.unknown(ev.Item)
	}
	evs := t.ensureStart()
	switch it.Type {
	case "message":
		for _, k := range append([]string(nil), t.order...) {
			if len(k) > 1 && k[0] == 'c' && keyOutput(k) == ev.OutputIndex {
				evs = append(evs, t.closePart(k)...)
			}
		}
		streamed := t.seen[ev.OutputIndex]
		for i, c := range it.Content {
			key := partKey("c", ev.OutputIndex, i)
			switch c.Type {
			case "output_text":
				t.fl.text = true
				if !streamed {
					evs = append(evs, t.deltaTo(key, core.Text(""), c.Text)...)
					evs = append(evs, t.closePart(key)...)
				}
			case "refusal":
				t.fl.refusal = true
				if !streamed {
					evs = append(evs, t.deltaTo(key, core.Part{Kind: core.PartRefusal}, c.Refusal)...)
					evs = append(evs, t.closePart(key)...)
				}
			}
		}
		return evs
	case "function_call":
		evs = append(evs, t.openCall(ev.OutputIndex, &it)...)
		st := t.calls[ev.OutputIndex]
		if args := argString(it.Arguments); !st.hadArgs && args != "" {
			if _, ok := t.open[st.key]; ok {
				evs = append(evs, core.Event{Kind: core.EventDelta, Index: t.open[st.key], Delta: args})
			}
		}
		return append(evs, t.closePart(st.key)...)
	case "reasoning":
		for _, k := range append([]string(nil), t.order...) {
			if (k[0] == 's' || k[0] == 'r') && keyOutput(k) == ev.OutputIndex {
				evs = append(evs, t.closePart(k)...)
			}
		}
	}
	// Reasoning, hosted-tool and unrecognized items are kept whole as
	// sealed state, in one part.
	typ := it.Type
	if typ == "" {
		typ = "unknown"
	}
	p := sealedPart(typ, ev.Item)
	data := p.Sealed.Data
	p.Sealed.Data = ""
	evs = append(evs, t.openPart(partKey("i", ev.OutputIndex, 0), p)...)
	evs = append(evs, core.Event{Kind: core.EventDelta, Index: t.open[partKey("i", ev.OutputIndex, 0)], Delta: data})
	return append(evs, t.closePart(partKey("i", ev.OutputIndex, 0))...)
}

// keyOutput extracts the output index from a part key.
func keyOutput(key string) int {
	var out int
	i := 2
	for ; i < len(key) && key[i] != '/'; i++ {
		out = out*10 + int(key[i]-'0')
	}
	return out
}

func (t *translator) finish(ev *wireEvent) ([]core.Event, bool, error) {
	var w wireResponse
	if err := json.Unmarshal(ev.Response, &w); err != nil {
		t.done = true
		return nil, false, &core.Error{
			Kind: core.ErrorKindProtocol, Provider: t.c.name, Executed: true,
			Message: "final stream event has no valid response object", Err: scrubbed{err: err, key: t.key},
		}
	}
	t.done = true
	evs := t.ensureStart()
	evs = append(evs, t.closeAll()...)
	if u := w.Usage.usage(); u != nil {
		evs = append(evs, core.Event{Kind: core.EventUsage, Usage: u})
	}
	status := "completed"
	reason := ""
	if ev.Type == "response.incomplete" {
		status = "incomplete"
		if w.IncompleteDetails != nil {
			reason = w.IncompleteDetails.Reason
		}
	}
	evs = append(evs, core.Event{Kind: core.EventStop, Stop: stopReason(status, reason, t.fl)})
	return evs, true, nil
}
