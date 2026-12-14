package headless

import (
	"context"
	"strings"
	"time"
)

// TurnStats are the timings and flags of one turn read with
// [Session.ReadTurn].
type TurnStats struct {
	// FirstText is the time from the start of the turn to the first text
	// delta of the main conversation (not a subagent's). It is zero unless
	// HasFirstText is set: without WithPartialMessages there are no deltas.
	FirstText    time.Duration
	HasFirstText bool
	// Match is the time from the start of the turn to the moment the
	// [TurnMatch] predicate first returned true; it is zero unless Matched
	// is set.
	Match   time.Duration
	Matched bool
	// Total is the time from the start of the turn to its result. It is
	// zero when the turn ended without one.
	Total time.Duration
	// Compacted reports that a [*CompactBoundary] arrived during the turn.
	Compacted bool
}

// TurnResult is what [Session.ReadTurn] collected from one turn.
type TurnResult struct {
	// Messages holds every message of the turn, in order, including the
	// result.
	Messages []Message
	// Result is the turn's result; nil when the turn ended without one.
	Result *Result
	// Text is the text of the main conversation's assistant messages,
	// joined. Thinking is the text of their thinking blocks.
	Text     string
	Thinking []string
	Stats    TurnStats
}

type turnConfig struct {
	start time.Time
	match func(string) bool
}

// TurnOption configures [Session.ReadTurn].
type TurnOption func(*turnConfig)

// TurnStart sets the instant the turn began, which the timings count
// from. The default is the moment ReadTurn is called: pass the time before
// [Session.Send] to include the write.
func TurnStart(t time.Time) TurnOption {
	return func(c *turnConfig) { c.start = t }
}

// TurnMatch records in [TurnStats.Match] when match first returns true.
// It is called after each text delta of the main conversation with all the
// text streamed so far in the turn, until it returns true. Use it to time
// the moment a known prefix or marker appears. It runs on the reading
// goroutine and must not block.
func TurnMatch(match func(streamed string) bool) TurnOption {
	return func(c *turnConfig) { c.match = match }
}

// ReadTurn reads the running turn, as [Session.Turn] does, and collects
// its messages, result, text, thinking and timings. Call it after Send;
// time is counted from the call unless [TurnStart] says otherwise. The
// clock is the one from [WithClock].
//
// Like [Session.Ask], when the result is an error ReadTurn returns the
// collected turn together with a [*ResultError]. If the session ends or ctx
// ends first, it returns what it collected so far with that error, and
// Result is nil.
func (s *Session) ReadTurn(ctx context.Context, opts ...TurnOption) (*TurnResult, error) {
	var cfg turnConfig
	for _, o := range opts {
		o(&cfg)
	}
	now := s.cfg.clock
	if now == nil {
		now = time.Now
	}
	if cfg.start.IsZero() {
		cfg.start = now()
	}
	tr := &TurnResult{}
	var text, streamed strings.Builder
	for m, err := range s.Turn(ctx) {
		if err != nil {
			tr.Text = text.String()
			return tr, err
		}
		tr.Messages = append(tr.Messages, m)
		switch m := m.(type) {
		case *StreamEvent:
			if m.ParentToolUseID != "" {
				break
			}
			delta, ok := m.TextDelta()
			if !ok {
				break
			}
			streamed.WriteString(delta)
			wantMatch := cfg.match != nil && !tr.Stats.Matched
			if tr.Stats.HasFirstText && !wantMatch {
				break
			}
			at := now().Sub(cfg.start)
			if !tr.Stats.HasFirstText {
				tr.Stats.FirstText, tr.Stats.HasFirstText = at, true
			}
			if wantMatch && cfg.match(streamed.String()) {
				tr.Stats.Match, tr.Stats.Matched = at, true
			}
		case *AssistantMessage:
			if m.ParentToolUseID == "" {
				text.WriteString(m.Text())
				tr.Thinking = append(tr.Thinking, m.Thinking()...)
			}
		case *CompactBoundary:
			tr.Stats.Compacted = true
		case *Result:
			tr.Result = m
			tr.Stats.Total = now().Sub(cfg.start)
		}
	}
	tr.Text = text.String()
	if tr.Result == nil {
		return tr, ErrNoResult
	}
	return tr, tr.Result.Err()
}
