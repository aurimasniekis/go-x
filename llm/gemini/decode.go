package gemini

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/aurimasniekis/go-x/llm/core"
)

type wireResponse struct {
	Candidates     []wireCandidate     `json:"candidates"`
	PromptFeedback *wirePromptFeedback `json:"promptFeedback"`
	UsageMetadata  *wireUsage          `json:"usageMetadata"`
	ModelVersion   string              `json:"modelVersion"`
	ResponseID     string              `json:"responseId"`
	Error          *wireError          `json:"error"`
}

type wireCandidate struct {
	Content *struct {
		Parts []json.RawMessage `json:"parts"`
	} `json:"content"`
	FinishReason string `json:"finishReason"`
}

type wirePromptFeedback struct {
	BlockReason        string `json:"blockReason"`
	BlockReasonMessage string `json:"blockReasonMessage"`
}

type wireUsage struct {
	PromptTokenCount        *int64 `json:"promptTokenCount"`
	CandidatesTokenCount    *int64 `json:"candidatesTokenCount"`
	CachedContentTokenCount *int64 `json:"cachedContentTokenCount"`
	ThoughtsTokenCount      *int64 `json:"thoughtsTokenCount"`
	ToolUsePromptTokenCount *int64 `json:"toolUsePromptTokenCount"`
}

// usage converts the metadata. Gemini counts cached tokens inside the prompt
// count and thinking tokens outside the candidate count.
func (u *wireUsage) usage() (core.Usage, bool) {
	out := core.Usage{
		Input: u.PromptTokenCount, Output: u.CandidatesTokenCount,
		CacheRead: u.CachedContentTokenCount, Reasoning: u.ThoughtsTokenCount,
		InputIncludesCache: true, OutputIncludesReasoning: false,
	}
	if u.ToolUsePromptTokenCount != nil {
		out.Input = core.Int64(*u.ToolUsePromptTokenCount + func() int64 {
			if u.PromptTokenCount != nil {
				return *u.PromptTokenCount
			}
			return 0
		}())
	}
	return out, out.Input != nil || out.Output != nil || out.CacheRead != nil || out.Reasoning != nil
}

// decoder turns generateContent responses, whole or chunk by chunk, into
// core events. It is used by one call at a time.
type decoder struct {
	model    string
	losses   []core.Loss
	classify func(status int, we *wireError) *core.Error

	started      bool
	next         int
	open         int
	openKind     core.PartKind
	calls        int
	finishReason string
	finished     bool
	stopped      bool
}

func (c *Client) newDecoder(model string, losses []core.Loss, secrets []string) *decoder {
	return &decoder{
		model: model, losses: losses, open: -1,
		classify: func(status int, we *wireError) *core.Error {
			return c.apiError(status, we, "", secrets)
		},
	}
}

func protocolError(format string, args ...any) *core.Error {
	return &core.Error{
		Kind: core.ErrorKindProtocol, Provider: providerName, Executed: true,
		Message: fmt.Sprintf(format, args...),
	}
}

func (d *decoder) closeOpen(evs *[]core.Event) {
	if d.open >= 0 {
		*evs = append(*evs, core.Event{Kind: core.EventPartStop, Index: d.open})
		d.open = -1
	}
}

func (d *decoder) startPart(evs *[]core.Event, p core.Part) int {
	idx := d.next
	d.next++
	*evs = append(*evs, core.Event{Kind: core.EventPartStart, Index: idx, Part: &p})
	return idx
}

// chunk consumes one response object and returns the events it produces.
// The events returned with an error are valid and precede it.
func (d *decoder) chunk(data []byte) ([]core.Event, error) {
	var w wireResponse
	if err := json.Unmarshal(data, &w); err != nil {
		return nil, protocolError("malformed response chunk: %v", err)
	}
	if w.Error != nil {
		e := d.classify(w.Error.Code, w.Error)
		// An error after the reply began is ambiguous: part of it may have
		// been produced already.
		e.Executed = e.Executed || d.started
		return nil, e
	}
	if len(w.Candidates) == 0 && w.PromptFeedback != nil && w.PromptFeedback.BlockReason != "" {
		msg := "the prompt was blocked: " + w.PromptFeedback.BlockReason
		if m := w.PromptFeedback.BlockReasonMessage; m != "" {
			msg += " (" + m + ")"
		}
		return nil, &core.Error{Kind: core.ErrorKindContentFilter, Provider: providerName, Type: w.PromptFeedback.BlockReason, Message: msg}
	}
	var evs []core.Event
	if !d.started {
		d.started = true
		model := w.ModelVersion
		if model == "" {
			model = d.model
		}
		evs = append(evs, core.Event{Kind: core.EventStart, ResponseID: w.ResponseID, Model: model, Losses: d.losses})
	}
	if len(w.Candidates) > 0 {
		cand := w.Candidates[0]
		if cand.Content != nil {
			for _, raw := range cand.Content.Parts {
				if err := d.part(&evs, raw); err != nil {
					return evs, err
				}
			}
		}
		if cand.FinishReason != "" {
			d.finishReason, d.finished = cand.FinishReason, true
		}
	}
	if w.UsageMetadata != nil {
		if u, ok := w.UsageMetadata.usage(); ok {
			evs = append(evs, core.Event{Kind: core.EventUsage, Usage: &u})
		}
	}
	if len(evs) > 0 && evs[0].Raw == nil {
		evs[0].Raw = append(json.RawMessage(nil), data...)
	}
	return evs, nil
}

func (d *decoder) part(evs *[]core.Event, raw json.RawMessage) error {
	var p wirePart
	if err := json.Unmarshal(raw, &p); err != nil {
		return protocolError("malformed part: %v", err)
	}
	// A part is known when it carries a function call or text. A signature
	// alone does not make it known: a signed inlineData or executableCode
	// part must still surface as an unknown event.
	known := p.FunctionCall != nil || p.Text != nil
	if !known {
		*evs = append(*evs, core.Event{Kind: core.EventUnknown, Raw: append(json.RawMessage(nil), raw...)})
	}
	switch {
	case p.FunctionCall != nil:
		d.closeOpen(evs)
		d.calls++
		id := p.FunctionCall.ID
		if id == "" {
			id = fmt.Sprintf("%s%d_%s", syntheticIDPrefix, d.calls, p.FunctionCall.Name)
		}
		args := string(p.FunctionCall.Args)
		if strings.TrimSpace(args) == "" || args == "null" {
			args = "{}"
		}
		idx := d.startPart(evs, core.Part{Kind: core.PartToolCall, ToolCall: &core.ToolCall{ID: id, Name: p.FunctionCall.Name}})
		*evs = append(*evs,
			core.Event{Kind: core.EventDelta, Index: idx, Delta: args},
			core.Event{Kind: core.EventPartStop, Index: idx})
	case p.Text != nil:
		if *p.Text != "" {
			kind := core.PartText
			if p.Thought {
				kind = core.PartReasoning
			}
			if d.open < 0 || d.openKind != kind {
				d.closeOpen(evs)
				part := core.Part{Kind: kind}
				if kind == core.PartReasoning {
					part.Reasoning = &core.ReasoningText{Summary: true}
				}
				d.open, d.openKind = d.startPart(evs, part), kind
			}
			*evs = append(*evs, core.Event{Kind: core.EventDelta, Index: d.open, Delta: *p.Text})
		}
	}
	if p.ThoughtSignature != "" {
		d.closeOpen(evs)
		idx := d.startPart(evs, core.Part{Kind: core.PartSealed, Sealed: &core.Sealed{
			Family: Family, Type: SealedThoughtSignature, Data: p.ThoughtSignature,
		}})
		*evs = append(*evs, core.Event{Kind: core.EventPartStop, Index: idx})
	}
	return nil
}

// finish ends the reply after the last chunk: it closes the open part and
// produces the stop event, or a protocol error when the reply is incomplete.
func (d *decoder) finish() ([]core.Event, error) {
	if !d.started {
		return nil, protocolError("the reply contained no data")
	}
	if !d.finished {
		return nil, protocolError("the reply ended without a finish reason")
	}
	var evs []core.Event
	d.closeOpen(&evs)
	d.stopped = true
	evs = append(evs, core.Event{Kind: core.EventStop, Stop: stopReason(d.finishReason, d.calls > 0)})
	return evs, nil
}

func stopReason(finish string, calls bool) core.StopReason {
	switch finish {
	case "STOP":
		if calls {
			return core.StopToolUse
		}
		return core.StopEndTurn
	case "MAX_TOKENS":
		return core.StopMaxTokens
	case "SAFETY", "RECITATION", "BLOCKLIST", "PROHIBITED_CONTENT", "SPII", "IMAGE_SAFETY", "IMAGE_PROHIBITED_CONTENT", "IMAGE_RECITATION":
		return core.StopContentFilter
	case "MALFORMED_FUNCTION_CALL", "UNEXPECTED_TOOL_CALL", "TOO_MANY_TOOL_CALLS":
		return core.StopError
	}
	return core.StopUnknown
}
