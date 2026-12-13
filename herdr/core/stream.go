package core

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sync"

	"github.com/aurimasniekis/go-x/herdr/core/internal/wire"
)

// AttachRequest opens a raw stream to a live terminal.
type AttachRequest struct {
	// Terminal is an address or name.
	Terminal string
	// Cols and Rows are the viewer's size in cells, 1 to 65535.
	Cols, Rows int
	// History is how many scrollback lines to show first (main screen
	// only).
	History int
	// Observe watches only: the viewer never types or resizes.
	Observe bool
	// Resumed joins passively: with no leader, the viewer takes control
	// only if the grid matches or was never set.
	Resumed bool
	// Display is the viewer's colors and cell size; nil means defaults.
	Display *Display
	// SizeControl asks for ordered SIZE_CONTROL notices (ChunkSizeControl).
	// It is requested only when the core lists the "size_control"
	// feature; check Stream.Negotiated for the answer.
	//
	// Experimental: the attach parameter is in herdr-core's unreleased
	// schema (0.1.23).
	SizeControl bool
	// ResizeNotifications asks an observer to receive RESIZE before
	// replacement paints (ChunkResize). It is requested only when the
	// core lists the "resize_notifications" feature.
	ResizeNotifications bool
}

// AttachFeatures says which optional stream behaviors the whole path to
// the terminal confirmed.
type AttachFeatures struct {
	// SizeControl: ordered ChunkSizeControl notices arrive.
	SizeControl bool
	// ResizeNotifications: ChunkResize precedes replacement paints.
	ResizeNotifications bool
	// AutomaticInput: Stream.WriteAutomatic is available.
	AutomaticInput bool
}

// ChunkKind says what a Chunk carries.
type ChunkKind int

// Chunk kinds.
const (
	// ChunkOutput is program output (Data).
	ChunkOutput ChunkKind = iota
	// ChunkResize announces the terminal's new grid (Size), to apply
	// before the output that follows.
	ChunkResize
	// ChunkSizeControl announces the grid and whether this viewer leads
	// (Size, Leader), to apply before the output that follows.
	ChunkSizeControl
)

// Chunk is one item of a stream, in order.
type Chunk struct {
	Kind ChunkKind
	// Data is the output, for ChunkOutput.
	Data []byte
	// Repaint marks the ChunkOutput that starts a paint replacing the
	// whole screen, so what came before it no longer matters to it: the
	// first output of the stream (the first paint), and the first output
	// after a ChunkResize. With ResizeNotifications negotiated, herdr-core
	// announces every replacement paint with a RESIZE, including the
	// fresh repaint a reader more than 4 MiB behind gets instead of the
	// backlog, so Repaint then also marks where output was skipped.
	// Without it, a catch-up repaint is not marked on the wire and
	// arrives as plain output. A paint may span several chunks; only the
	// first is marked.
	Repaint bool
	// Size is the grid, for ChunkResize and ChunkSizeControl.
	Size Size
	// Leader reports that this viewer controls the grid, for
	// ChunkSizeControl.
	Leader bool
}

// StreamEnd is why the core ended a stream.
type StreamEnd struct {
	// Reason is why the program ended (as in Terminal.Reason), or why the
	// stream closed, such as "size_control_lost".
	Reason Reason `json:"reason"`
	// ExitCode and Signal are the program's, when known.
	ExitCode *int `json:"exit_code,omitempty"`
	Signal   *int `json:"signal,omitempty"`
}

// Stream is an attached terminal: its first paint, then its raw output,
// with keystrokes and control frames going the other way.
//
// A Stream is safe for one reader (Next or Read, not both at once) and
// any number of concurrent writers. Credit for output is returned to the
// core as Next and Read hand it out, so the core never sends more than
// its window (256 KiB) ahead of the reader and a slow reader never
// loses output; a reader more than 4 MiB behind gets a fresh repaint
// (see Chunk.Repaint for how to notice it).
type Stream struct {
	ch   *channel
	term Terminal
	feat AttachFeatures

	// Owned by the one reader: painted is set once output arrived;
	// repaint marks the next output as a replacement paint.
	painted bool
	repaint bool

	rmu  sync.Mutex
	rest []byte
}

// Attach opens a raw stream to a live terminal (terminal.attach). The
// first paint (screen, optional history, latest status report and title)
// arrives before live output. An active attach, typing, a resize or
// gaining focus claims control of the grid unless Observe is set.
//
// Errors: a *Error with KindNotFound, KindMachineUnknown, KindFinished,
// KindUnavailable or KindDenied; ErrUnsupported; ErrInvalid for a size
// out of range.
func (c *Client) Attach(ctx context.Context, req AttachRequest) (*Stream, error) {
	const method = "terminal.attach"
	if err := c.need(method); err != nil {
		return nil, err
	}
	if !validCells(req.Cols) || !validCells(req.Rows) {
		return nil, fmt.Errorf("core: %s: %w: size %dx%d", method, ErrInvalid, req.Cols, req.Rows)
	}
	p := attachParams{
		Terminal: req.Terminal, Cols: req.Cols, Rows: req.Rows, History: req.History,
		Observe: req.Observe, Resumed: req.Resumed, Display: req.Display, Caller: c.caller,
		SizeControl:         req.SizeControl && c.Supports("size_control"),
		ResizeNotifications: req.ResizeNotifications && c.Supports("resize_notifications"),
	}
	var r attachResult
	ch, err := c.call(ctx, method, p, &r, true)
	if err != nil {
		return nil, err
	}
	if ch == nil {
		return nil, fmt.Errorf("core: %s: %w: no stream channel", method, ErrProtocol)
	}
	return &Stream{
		ch:   ch,
		term: r.Terminal,
		feat: AttachFeatures{
			SizeControl:         r.SizeControl,
			ResizeNotifications: r.ResizeNotifications,
			AutomaticInput:      r.AutomaticInput && c.Supports("automatic_input"),
		},
	}, nil
}

func validCells(n int) bool { return n >= 1 && n <= 0xffff }

// Terminal returns the terminal as it was when the stream opened.
func (s *Stream) Terminal() Terminal { return s.term }

// Negotiated returns the optional behaviors the core confirmed.
func (s *Stream) Negotiated() AttachFeatures { return s.feat }

// Next returns the next chunk: output, or a size notice to apply before
// the output that follows. Chunk.Repaint marks output that replaces the
// screen. At the end it returns io.EOF once the core
// closed the stream (see End), ErrClosed after Close, an error wrapping
// ErrConnectionLost, or the context's error, wrapped.
func (s *Stream) Next(ctx context.Context) (Chunk, error) {
	for {
		it, err := s.ch.next(ctx)
		if err != nil {
			return Chunk{}, streamErr(err)
		}
		switch it.kind {
		case wire.Data:
			s.ch.credit(len(it.payload))
			c := Chunk{Kind: ChunkOutput, Data: it.payload, Repaint: !s.painted || s.repaint}
			s.painted, s.repaint = true, false
			return c, nil
		case wire.Resize, wire.SizeControl:
			cols, rows, flags, err := wire.ParseSize(it.payload)
			if err != nil {
				continue
			}
			size := Size{Cols: int(cols), Rows: int(rows)}
			if it.kind == wire.Resize {
				s.repaint = true
				return Chunk{Kind: ChunkResize, Size: size}, nil
			}
			return Chunk{Kind: ChunkSizeControl, Size: size, Leader: flags&1 != 0}, nil
		}
	}
}

func streamErr(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, ErrClosed) || errors.Is(err, ErrConnectionLost) {
		return err
	}
	return fmt.Errorf("core: stream: %w", err)
}

// Read reads output, skipping size notices, so a Stream works with
// io.Copy. It blocks until output arrives and returns io.EOF at the end.
func (s *Stream) Read(p []byte) (int, error) {
	s.rmu.Lock()
	defer s.rmu.Unlock()
	if s.ch.isClosing() {
		s.rest = nil
		return 0, ErrClosed
	}
	for len(s.rest) == 0 {
		c, err := s.Next(context.Background())
		if err != nil {
			return 0, err
		}
		if c.Kind == ChunkOutput {
			s.rest = c.Data
		}
	}
	n := copy(p, s.rest)
	s.rest = s.rest[n:]
	return n, nil
}

// Write types p into the terminal, as DATA frames of at most 16 MiB.
// Observers' input is ignored by the core. Write has no context: it
// waits while the core is not reading, until Client.Close ends it.
//
// Errors: ErrStreamEnded (which also matches io.ErrClosedPipe) once the
// core ended the stream; ErrClosed after Close; an error wrapping
// ErrConnectionLost. Resize, Focus, SetFacts and WriteAutomatic return
// the same errors.
func (s *Stream) Write(p []byte) (int, error) {
	return s.write(wire.Data, p)
}

// WriteAutomatic sends terminal-generated replies (answers to the
// program's queries), which do not count as human activity. It returns
// ErrUnsupported unless both the core and the attach path negotiated
// automatic input (Negotiated().AutomaticInput); send such replies with
// Write then. Otherwise its errors are those of Write.
func (s *Stream) WriteAutomatic(p []byte) (int, error) {
	if !s.feat.AutomaticInput {
		return 0, fmt.Errorf("core: stream: automatic input: %w", ErrUnsupported)
	}
	return s.write(wire.AutomaticInput, p)
}

func (s *Stream) write(kind byte, p []byte) (int, error) {
	n := 0
	for len(p) > 0 {
		part := p[:min(len(p), wire.MaxPayload)]
		if err := s.ch.send(kind, part); err != nil {
			return n, err
		}
		n += len(part)
		p = p[len(part):]
	}
	return n, nil
}

// Resize resizes the terminal to cols by rows and claims control of the
// grid. Both must be 1 to 65535 (ErrInvalid otherwise); its other
// errors are those of Write.
func (s *Stream) Resize(cols, rows int) error {
	if !validCells(cols) || !validCells(rows) {
		return fmt.Errorf("core: stream: %w: size %dx%d", ErrInvalid, cols, rows)
	}
	return s.ch.send(wire.Resize, wire.Size(uint16(cols), uint16(rows)))
}

// Focus reports that the viewer gained (true) or lost (false) focus.
// Gaining focus claims control of the grid. Its errors are those of
// Write.
func (s *Stream) Focus(on bool) error {
	b := byte(0)
	if on {
		b = 1
	}
	return s.ch.send(wire.Focus, []byte{b})
}

// SetFacts sends the viewer's display facts. preferred, when not nil, is
// the grid the viewer prefers: with size control, the core applies it
// while this viewer leads, without claiming control. Its errors are
// those of Write.
func (s *Stream) SetFacts(d Display, preferred *Size) error {
	facts := struct {
		Display
		Size *Size `json:"size,omitempty"`
	}{d, preferred}
	b, err := json.Marshal(facts)
	if err != nil {
		return fmt.Errorf("core: stream: %w", err)
	}
	return s.ch.send(wire.Facts, b)
}

// End returns why the core ended the stream, and false while it runs or
// when it ended otherwise (Close, a lost connection).
func (s *Stream) End() (StreamEnd, bool) {
	reason, ok := s.ch.endReason()
	if !ok || len(reason) == 0 {
		return StreamEnd{}, false
	}
	var e StreamEnd
	if err := json.Unmarshal(reason, &e); err != nil {
		return StreamEnd{}, false
	}
	return e, true
}

// Close detaches: it sends CLOSE, and the core discards queued output.
// The terminal keeps running. Later reads return ErrClosed. Close only
// queues the frame, so it never blocks on a core that stopped reading. It
// is idempotent.
func (s *Stream) Close() error {
	return s.ch.close()
}
