package core

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"slices"
	"sync"

	"github.com/aurimasniekis/go-x/herdr/core/internal/wire"
)

// maxEventLine bounds one event line. A missed snapshot lists every
// matching terminal, so it is far larger than an event; a line past this
// ends the subscription with ErrProtocol.
const maxEventLine = 64 << 20

// EventType is the type of an Event. Unknown values pass through.
type EventType string

// Event types. The core sends the first thirteen as "event"
// notifications; EventHeartbeat and EventMissed are its other two
// notifications.
const (
	// EventCreated: a terminal was created (Record), or reappeared after
	// its machine's line came back (replace the record).
	EventCreated EventType = "created"
	// EventLost: a kept terminal's program was lost; it stays live and
	// waits for a new shell (End).
	EventLost EventType = "lost"
	// EventRestarted: a kept terminal got its new shell (Record); attach
	// again.
	EventRestarted EventType = "restarted"
	// EventKeep: the keep flag changed (Keep).
	EventKeep EventType = "keep"
	// EventFinished: the program ended for good (End).
	EventFinished EventType = "finished"
	// EventRemoved: the terminal was removed.
	EventRemoved EventType = "removed"
	// EventStatus: the program's OSC 7501 records changed (Status).
	EventStatus EventType = "status"
	// EventTurn: a turn ended (Turn).
	EventTurn EventType = "turn"
	// EventTitle: the window title changed (Title).
	EventTitle EventType = "title"
	// EventLabels: the labels changed (Labels), with Record when the
	// terminal newly matches the subscription's filter.
	EventLabels EventType = "labels"
	// EventSize: the grid changed (Size).
	EventSize EventType = "size"
	// EventForeground: what runs in the terminal changed (Foreground, nil
	// when nothing does).
	EventForeground EventType = "foreground"
	// EventDoc: a document changed (Doc). It has no Terminal; Machine
	// names the added machine it changed on, if not here.
	EventDoc EventType = "doc"
	// EventHeartbeat arrives every 15s without other events, with the
	// current Seq.
	EventHeartbeat EventType = "heartbeat"
	// EventMissed replaces events the subscriber fell behind on with a
	// fresh snapshot (Missed). Refetch documents after it.
	EventMissed EventType = "missed"
)

// Event is one notification from a subscription. Exactly one typed
// payload field is set, according to Type; Data always holds the raw
// data, so types this package does not know pass through.
type Event struct {
	// Type says what happened.
	Type EventType
	// Seq rises by one per event, in order. It restarts with each core
	// process.
	Seq uint64
	// Terminal is the terminal's address; empty for doc, heartbeat and
	// missed.
	Terminal string
	// Machine is the added machine a doc event comes from; empty here.
	Machine string
	// Data is the event's raw data.
	Data json.RawMessage

	// Record is the whole terminal, for created, restarted, and labels
	// when the terminal newly matches the filter.
	Record *Terminal
	// End is how the program ended, for lost and finished.
	End *TerminalEnd
	// Keep is the keep flag, for keep.
	Keep *bool
	// Status is the new status, for status.
	Status *StatusChange
	// Turn is the ended turn, for turn.
	Turn *TurnChange
	// Title is the new title, for title.
	Title *string
	// Labels are all labels now, for labels.
	Labels map[string]string
	// Size is the new grid, for size.
	Size *Size
	// Foreground is what runs now, for foreground; nil when nothing does.
	Foreground *Foreground
	// Doc is the changed document, for doc.
	Doc *DocChange
	// Missed is the fresh snapshot, for missed.
	Missed *Snapshot
}

// TerminalEnd is how a terminal's program ended or was lost.
type TerminalEnd struct {
	Reason   Reason `json:"reason"`
	ExitCode *int   `json:"exit_code"`
	Signal   *int   `json:"signal"`
	// FinishedMS is when it finished, in ms since the epoch; nil when
	// lost.
	FinishedMS *int64 `json:"finished_ms"`
}

// StatusChange is a terminal's new OSC 7501 state.
type StatusChange struct {
	// Status is the root record; nil when cleared.
	Status *Status `json:"status"`
	// Records holds every other record by id.
	Records map[string]Status `json:"records"`
	// Reported says whether the program ever reported.
	Reported bool `json:"reported"`
	// StatusMS is when the root state last changed, in ms since the
	// epoch; nil when unknown or omitted by an older core.
	StatusMS *int64 `json:"status_ms"`
}

// TurnChange is a turn that ended.
type TurnChange struct {
	// Turn is the turn counter after the turn ended.
	Turn uint64 `json:"turn"`
	// State is the status word the turn ended on.
	State StatusState `json:"state"`
}

// DocChange is a document's new version. The event carries no value:
// read it with GetDoc (with the event's Machine as on).
type DocChange struct {
	Name    string `json:"name"`
	Version uint64 `json:"version"`
}

// Snapshot is the state a subscription starts from, or restarts from
// after EventMissed.
type Snapshot struct {
	// Seq is the sequence number the snapshot is current to.
	Seq uint64 `json:"seq"`
	// Terminals are the matching terminals.
	Terminals []Terminal `json:"terminals"`
	// Labels is the subscription's label filter, which a View applies:
	// a terminal whose labels no longer match leaves the view.
	Labels map[string]string `json:"-"`
}

// SubscribeRequest selects the events a subscription hears. Zero fields
// select everything; naming anything narrows.
type SubscribeRequest struct {
	// Terminal hears one terminal only.
	Terminal string
	// ChildrenOf hears the children of this terminal.
	ChildrenOf string
	// Labels hears terminals carrying all of these labels.
	Labels map[string]string
	// Docs hears these documents: names, or prefixes ending in "*".
	// Naming documents alone hears documents only (with an empty
	// snapshot); with no names, every document is heard unless a
	// terminal filter is set.
	Docs []string
}

// Subscription is an event stream: a snapshot, then every change in
// order. Credit is returned as Next consumes, so the core never runs more
// than its window ahead; a subscriber that falls behind gets EventMissed
// with a fresh snapshot instead of the backlog.
//
// A Subscription is safe for one reader (Next or All) plus Close from any
// goroutine.
type Subscription struct {
	ch     *channel
	snap   Snapshot
	labels map[string]string
	log    func(msg string, args ...any)

	mu    sync.Mutex // serializes readers
	lines wire.Lines
}

// Subscribe opens an event stream (events.subscribe). Subscribe before
// reading what you watch: the snapshot holds terminals, not documents,
// and changes while disconnected are not replayed.
//
// Errors: a *Error with KindNotFound, KindMachineUnknown or KindDenied;
// ErrUnsupported; ErrProtocol when the core opens no stream.
func (c *Client) Subscribe(ctx context.Context, req SubscribeRequest) (*Subscription, error) {
	const method = "events.subscribe"
	if err := c.need(method); err != nil {
		return nil, err
	}
	labels := maps.Clone(req.Labels)
	p := subscribeParams{Terminal: req.Terminal, ChildrenOf: req.ChildrenOf, Labels: labels, Docs: slices.Clone(req.Docs)}
	var r subscribeResult
	ch, err := c.call(ctx, method, p, &r, true)
	if err != nil {
		return nil, err
	}
	if ch == nil {
		return nil, fmt.Errorf("core: %s: %w: no event channel", method, ErrProtocol)
	}
	if r.Terminals == nil {
		r.Terminals = []Terminal{}
	}
	return &Subscription{
		ch:     ch,
		snap:   Snapshot{Seq: r.Seq, Terminals: r.Terminals, Labels: labels},
		labels: labels,
		log:    c.log.Debug,
		lines:  wire.Lines{Max: maxEventLine},
	}, nil
}

// Snapshot returns the state the subscription started from.
func (s *Subscription) Snapshot() Snapshot { return s.snap }

// Next returns the next event. At the end it returns io.EOF once the core
// closed the stream, ErrClosed after Close, an error wrapping
// ErrConnectionLost or ErrProtocol, or the context's error, wrapped.
// Lines that are not notifications are skipped.
func (s *Subscription) Next(ctx context.Context) (Event, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for {
		if s.ch.isClosing() {
			return Event{}, ErrClosed
		}
		for {
			line, ok := s.lines.Next()
			if !ok {
				break
			}
			ev, err := decodeNotification(line)
			if err != nil {
				s.log("core: skipping an event line", "error", err)
				continue
			}
			if ev.Missed != nil {
				ev.Missed.Labels = s.labels
			}
			return ev, nil
		}
		it, err := s.ch.next(ctx)
		if err != nil {
			return Event{}, streamErr(err)
		}
		if it.kind != wire.Data {
			continue
		}
		s.ch.credit(len(it.payload))
		if err := s.lines.Write(it.payload); err != nil {
			_ = s.ch.close()
			return Event{}, fmt.Errorf("core: events: %w: %w", ErrProtocol, err)
		}
	}
}

// All ranges over events until the stream ends: io.EOF ends it quietly,
// any other error is yielded once with a zero Event.
func (s *Subscription) All(ctx context.Context) iter.Seq2[Event, error] {
	return func(yield func(Event, error) bool) {
		for {
			ev, err := s.Next(ctx)
			if errors.Is(err, io.EOF) {
				return
			}
			if err != nil {
				yield(Event{}, err)
				return
			}
			if !yield(ev, nil) {
				return
			}
		}
	}
}

// Close ends the subscription. Later Next calls return ErrClosed. Close
// is idempotent.
func (s *Subscription) Close() error {
	return s.ch.close()
}

var errNotification = errors.New("not a notification")

// decodeNotification decodes one event line.
func decodeNotification(line []byte) (Event, error) {
	var n struct {
		Method string          `json:"method"`
		Params json.RawMessage `json:"params"`
	}
	if err := json.Unmarshal(line, &n); err != nil {
		return Event{}, fmt.Errorf("%w: %w", errNotification, err)
	}
	var p struct {
		Seq       uint64          `json:"seq"`
		Type      EventType       `json:"type"`
		Terminal  string          `json:"terminal"`
		Machine   string          `json:"machine"`
		Data      json.RawMessage `json:"data"`
		Terminals []Terminal      `json:"terminals"`
	}
	if err := json.Unmarshal(n.Params, &p); err != nil {
		return Event{}, fmt.Errorf("%w: %s: %w", errNotification, n.Method, err)
	}
	switch n.Method {
	case "heartbeat":
		return Event{Type: EventHeartbeat, Seq: p.Seq}, nil
	case "missed":
		if p.Terminals == nil {
			p.Terminals = []Terminal{}
		}
		return Event{Type: EventMissed, Seq: p.Seq, Data: n.Params, Missed: &Snapshot{Seq: p.Seq, Terminals: p.Terminals}}, nil
	case "event":
	default:
		return Event{}, fmt.Errorf("%w: method %q", errNotification, n.Method)
	}
	ev := Event{Type: p.Type, Seq: p.Seq, Terminal: p.Terminal, Machine: p.Machine, Data: p.Data}
	ev.decodeData()
	return ev, nil
}

// decodeData sets the typed payload for the event's type. Data that does
// not decode leaves it nil.
func (ev *Event) decodeData() {
	data := ev.Data
	switch ev.Type {
	case EventCreated, EventRestarted:
		ev.Record = decodeAs[Terminal](data)
	case EventLost, EventFinished:
		ev.End = decodeAs[TerminalEnd](data)
	case EventKeep:
		if v := decodeAs[struct {
			Keep bool `json:"keep"`
		}](data); v != nil {
			ev.Keep = &v.Keep
		}
	case EventStatus:
		ev.Status = decodeAs[StatusChange](data)
	case EventTurn:
		ev.Turn = decodeAs[TurnChange](data)
	case EventTitle:
		if v := decodeAs[struct {
			Title string `json:"title"`
		}](data); v != nil {
			ev.Title = &v.Title
		}
	case EventLabels:
		if v := decodeAs[struct {
			Labels map[string]string `json:"labels"`
			Record *Terminal         `json:"record"`
		}](data); v != nil {
			ev.Labels = v.Labels
			if ev.Labels == nil {
				ev.Labels = map[string]string{}
			}
			ev.Record = v.Record
		}
	case EventSize:
		ev.Size = decodeAs[Size](data)
	case EventForeground:
		ev.Foreground = decodeAs[Foreground](data)
	case EventDoc:
		ev.Doc = decodeAs[DocChange](data)
	default:
		// removed carries nothing; unknown types keep only Data.
	}
}

// decodeAs decodes a JSON object; anything else is nil.
func decodeAs[T any](data json.RawMessage) *T {
	data = bytes.TrimSpace(data)
	if len(data) == 0 || data[0] != '{' {
		return nil
	}
	var v T
	if json.Unmarshal(data, &v) != nil {
		return nil
	}
	return &v
}
