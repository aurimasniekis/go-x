package coretest

import (
	"encoding/json"
	"strings"

	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/herdr/core/internal/wire"
)

// Paint returns the bytes the fake sends as a terminal's paint (the
// first paint on attach, and each replacement paint): home the cursor,
// clear the screen, then screen with each newline sent as CRLF.
func Paint(screen string) []byte {
	return []byte("\x1b[H\x1b[2J" + strings.ReplaceAll(screen, "\n", "\r\n"))
}

type frame struct {
	kind    byte
	payload []byte
	// rest marks the remainder of a frame whose start was sent: it is
	// kept through a catch-up, so an event line is never cut.
	rest bool
}

// outStream is one stream channel to a client, attach or events, with
// herdr-core's flow control: at most the credit window of DATA is sent
// ahead of what the client consumed; the rest queues in order, and a
// queue past the lag limit is replaced by a fresh paint or snapshot.
// All fields are guarded by Core.mu.
type outStream struct {
	conn   *conn
	id     uint32
	credit int
	queue  []frame
	queued int
	done   bool // CLOSE sent or queued, or dropped
	// catching is set while catchUp sends, so a paint or snapshot larger
	// than the lag limit queues instead of starting over.
	catching bool

	// Attach streams.
	term       *term
	observe    bool
	resizeNote bool

	// Subscriptions.
	sub *subscription
}

// send sends or queues one frame.
func (s *outStream) send(kind byte, payload []byte) {
	if s.done {
		return
	}
	if kind == wire.Close {
		s.done = true
	}
	switch {
	case len(s.queue) == 0 && kind == wire.Data:
		n := min(s.credit, len(payload))
		if n > 0 {
			s.conn.write(s.id, wire.Data, payload[:n])
			s.credit -= n
			payload = payload[n:]
		}
		if len(payload) == 0 {
			return
		}
		s.queue = append(s.queue, frame{kind: kind, payload: payload, rest: n > 0})
	case len(s.queue) == 0:
		s.write(kind, payload)
		return
	default:
		s.queue = append(s.queue, frame{kind: kind, payload: payload})
	}
	if kind == wire.Data {
		s.queued += len(payload)
		if s.queued > s.conn.c.cfg.lag && !s.catching {
			s.catching = true
			s.catchUp()
			s.catching = false
		}
	}
}

func (s *outStream) write(kind byte, payload []byte) {
	s.conn.write(s.id, kind, payload)
	if kind == wire.Close {
		s.drop()
	}
}

// addCredit returns consumed bytes and sends what they allow.
func (s *outStream) addCredit(n int) {
	s.credit += n
	for len(s.queue) > 0 {
		f := s.queue[0]
		if f.kind != wire.Data {
			s.queue = s.queue[1:]
			s.write(f.kind, f.payload)
			continue
		}
		n := min(s.credit, len(f.payload))
		if n == 0 {
			return
		}
		s.conn.write(s.id, wire.Data, f.payload[:n])
		s.credit -= n
		s.queued -= n
		if n < len(f.payload) {
			s.queue[0].payload, s.queue[0].rest = f.payload[n:], true
			return
		}
		s.queue = s.queue[1:]
	}
}

// catchUp drops the backlog: an attach stream gets a fresh paint, a
// subscription a missed notification with a fresh snapshot.
func (s *outStream) catchUp() {
	if len(s.queue) > 0 && s.queue[0].rest {
		s.queue, s.queued = s.queue[:1], len(s.queue[0].payload)
	} else {
		s.queue, s.queued = nil, 0
	}
	if s.term != nil {
		s.repaint()
		return
	}
	c := s.conn.c
	s.sendLine("missed", map[string]any{"seq": c.seq, "terminals": c.snapshot(s.sub)})
}

// repaint sends a replacement paint, announced by RESIZE when the viewer
// asked for resize notifications.
func (s *outStream) repaint() {
	if s.resizeNote {
		s.send(wire.Resize, wire.Size(uint16(s.term.t.Cols), uint16(s.term.t.Rows)))
	}
	s.send(wire.Data, Paint(s.term.screen))
}

// sendLine sends one notification line on a subscription.
func (s *outStream) sendLine(method string, params any) {
	b, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "method": method, "params": params})
	if err != nil {
		s.conn.c.tb.Errorf("coretest: %v", err)
		return
	}
	s.send(wire.Data, append(b, '\n'))
}

// end sends CLOSE with reason (nil for an empty one) after what is queued.
func (s *outStream) end(reason any) {
	var b []byte
	if reason != nil {
		b, _ = json.Marshal(reason)
	}
	s.send(wire.Close, b)
}

// drop forgets the stream.
func (s *outStream) drop() {
	s.done = true
	s.queue, s.queued = nil, 0
	delete(s.conn.chans, s.id)
	if s.term != nil {
		delete(s.term.streams, s)
	}
	delete(s.conn.c.subs, s)
}

// streamFrame handles a frame from a client on a stream channel.
func (c *Core) streamFrame(cn *conn, f wire.Frame) {
	c.mu.Lock()
	s := cn.chans[f.Channel]
	if s == nil {
		c.mu.Unlock()
		return
	}
	var in *Input
	switch f.Kind {
	case wire.Credit:
		if len(f.Payload) == 4 {
			s.addCredit(int(uint32(f.Payload[0]) | uint32(f.Payload[1])<<8 | uint32(f.Payload[2])<<16 | uint32(f.Payload[3])<<24))
		}
	case wire.Close:
		s.write(wire.Close, nil)
	case wire.Data, wire.AutomaticInput:
		if s.term == nil || s.observe || !s.term.t.Live() {
			break
		}
		auto := f.Kind == wire.AutomaticInput
		if auto {
			s.term.automatic = append(s.term.automatic, f.Payload...)
		} else {
			s.term.typed = append(s.term.typed, f.Payload...)
		}
		in = &Input{Terminal: s.term.t.Address, Data: f.Payload, Automatic: auto}
	case wire.Resize:
		cols, rows, _, err := wire.ParseSize(f.Payload)
		if err != nil || s.term == nil || s.observe || cols == 0 || rows == 0 {
			break
		}
		size := core.Size{Cols: int(cols), Rows: int(rows)}
		s.term.resizes = append(s.term.resizes, size)
		c.resize(s.term, size, s)
	}
	fn := c.onInput
	c.mu.Unlock()
	if in != nil && fn != nil {
		fn(*in)
	}
}

// resize sets a terminal's grid; observers that asked for resize
// notifications, other than from, get RESIZE and a replacement paint.
// c.mu must be held.
func (c *Core) resize(tm *term, size core.Size, from *outStream) {
	if tm.t.Cols == size.Cols && tm.t.Rows == size.Rows {
		return
	}
	tm.t.Cols, tm.t.Rows = size.Cols, size.Rows
	c.emit(tm, core.EventSize, size)
	for s := range tm.streams {
		if s != from && s.resizeNote {
			s.repaint()
		}
	}
}
