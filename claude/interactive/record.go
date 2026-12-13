package interactive

import (
	"context"
	"errors"
	"fmt"
	"io"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/herdr/core"
	"github.com/aurimasniekis/go-x/term/recording"
)

// Observe attaches as an observer: the stream carries the terminal's output
// (its first paint first) and never types or resizes. A cols or rows of 0
// uses the terminal's current grid. The caller closes the stream.
//
// Errors: [ErrFinished]; core.ErrUnsupported on a core without attach; a
// *core.Error.
func (s *Session) Observe(ctx context.Context, cols, rows int) (*core.Stream, error) {
	return s.attach(ctx, cols, rows, true)
}

// Takeover attaches as a person would, at the terminal's current size so the
// grid does not change: what the stream writes is typed into the session. The
// caller closes the stream to hand the session back.
//
// Errors: as [Session.Observe].
func (s *Session) Takeover(ctx context.Context) (*core.Stream, error) {
	return s.attach(ctx, 0, 0, false)
}

func (s *Session) attach(ctx context.Context, cols, rows int, observe bool) (*core.Stream, error) {
	if cols <= 0 || rows <= 0 {
		t, err := s.fetch(ctx)
		if err != nil {
			return nil, err
		}
		if !t.Live() {
			return nil, fmt.Errorf("interactive: attach %s: %w", s.addr(), ErrFinished)
		}
		cols, rows = t.Cols, t.Rows
	}
	st, err := s.c.core.Attach(ctx, core.AttachRequest{
		Terminal: s.addr(), Cols: cols, Rows: rows, Observe: observe, ResizeNotifications: true,
	})
	if err != nil {
		if core.KindOf(err) == core.KindFinished {
			return nil, fmt.Errorf("interactive: attach: %w", errors.Join(ErrFinished, err))
		}
		return nil, fmt.Errorf("interactive: attach: %w", err)
	}
	return st, nil
}

// HoldSize resizes the terminal to size and keeps a viewer attached that
// leads the grid, so the program keeps drawing at that size until release is
// called. Output is read and discarded meanwhile. release is safe to call
// more than once; it returns the error of closing the stream.
//
// The hold is only as strong as the core's rule for who leads the grid: an
// attach, typing, a resize or a focus by anyone else claims control, so the
// hold silently ends when a person attaches to the terminal. Follow
// [Session.Events] (EventSize) to notice.
//
// Errors: [ErrInvalid] for a size with a zero or negative side; [ErrFinished];
// core.ErrInvalid for a size out of range.
func (s *Session) HoldSize(ctx context.Context, size core.Size) (release func() error, err error) {
	if size.Cols <= 0 || size.Rows <= 0 {
		return nil, fmt.Errorf("%w: hold size %dx%d", ErrInvalid, size.Cols, size.Rows)
	}
	st, err := s.attach(ctx, size.Cols, size.Rows, false)
	if err != nil {
		return nil, err
	}
	if err := st.Resize(size.Cols, size.Rows); err != nil {
		_ = st.Close()
		return nil, fmt.Errorf("interactive: hold size: %w", err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = io.Copy(io.Discard, st)
	}()
	var once sync.Once
	var cerr error
	return func() error {
		once.Do(func() {
			cerr = st.Close()
			<-done
		})
		return cerr
	}, nil
}

type recordConfig struct {
	hub        *recording.Hub
	run        string
	flush      time.Duration
	retries    int
	retryDelay time.Duration
}

// RecordOption configures [Session.Record].
type RecordOption func(*recordConfig)

// RecordTo publishes every record to hub under the name run as it is
// written, for live viewers (see recording.Hub).
func RecordTo(hub *recording.Hub, run string) RecordOption {
	return func(c *recordConfig) { c.hub, c.run = hub, run }
}

// RecordFlushEvery sets how often buffered records are flushed to disk
// (default one second).
func RecordFlushEvery(d time.Duration) RecordOption {
	return func(c *recordConfig) {
		if d > 0 {
			c.flush = d
		}
	}
}

// RecordReattach sets how many attaches in a row may fail before Record gives
// up (default 5), and the wait between them (default 250ms). The wait is also
// the shortest time between two attaches: a stream that ends soon after it
// started, again and again, is not reattached faster than that.
func RecordReattach(attempts int, delay time.Duration) RecordOption {
	return func(c *recordConfig) {
		if attempts > 0 {
			c.retries = attempts
		}
		c.retryDelay = delay
	}
}

// Record writes the session's terminal output to w until the program ends
// (it returns nil after a close record) or ctx ends. w stays open: the
// caller owns it and closes it.
//
// The recording starts with an open record holding the grid, then holds the
// output as the core streams it: size records when the grid changes, and gap
// records where output may be missing, for a replacement paint the core sends
// a reader that fell behind ("repaint") and for the time between a lost stream
// and the next attach ("reattach"). A stream that ends while the terminal
// lives is attached again. Disk failures never stop the recording, as
// recording.Writer.Add promises; they are logged.
//
// Errors: [ErrFinished] when the terminal had finished before it started; the
// context's error; the error of a stream lost with the connection; the
// last attach error after the attempts of [RecordReattach]; recording.ErrClosed
// when w is closed while recording.
func (s *Session) Record(ctx context.Context, w *recording.Writer, opts ...RecordOption) error {
	cfg := recordConfig{flush: time.Second, retries: 5, retryDelay: 250 * time.Millisecond}
	for _, o := range opts {
		o(&cfg)
	}
	t, err := s.fetch(ctx)
	if err != nil {
		return err
	}
	if !t.Live() {
		return ErrFinished
	}
	r := &recorder{s: s, w: w, cfg: cfg}
	r.attach = func(ctx context.Context, cols, rows int) (chunkSource, error) {
		return s.attach(ctx, cols, rows, true)
	}
	stop := make(chan struct{})
	flushed := make(chan struct{})
	go func() {
		defer close(flushed)
		tick := time.NewTicker(cfg.flush)
		defer tick.Stop()
		for {
			select {
			case <-stop:
				return
			case <-tick.C:
				if err := w.Flush(); err != nil {
					s.c.log.Warn("interactive: flush recording", "err", err)
				}
			}
		}
	}()
	defer func() {
		close(stop)
		<-flushed
		_ = w.Flush()
	}()
	return r.run(ctx, *t)
}

// chunkSource is the part of a stream the recorder reads.
type chunkSource interface {
	Next(ctx context.Context) (core.Chunk, error)
	Close() error
}

type recorder struct {
	s      *Session
	w      *recording.Writer
	cfg    recordConfig
	attach func(ctx context.Context, cols, rows int) (chunkSource, error)
	// size is the grid the recording is at after the records so far.
	size core.Size
}

// add numbers and publishes a record. It returns an error only when the
// writer cannot take records at all.
func (r *recorder) add(rec recording.Record) error {
	out, err := r.w.Add(rec)
	if err != nil && (errors.Is(err, recording.ErrClosed) || errors.Is(err, recording.ErrInvalid)) {
		return err
	}
	if err != nil {
		r.s.c.log.Warn("interactive: record", "err", err)
	}
	if r.cfg.hub != nil {
		r.cfg.hub.Publish(r.cfg.run, out)
	}
	return nil
}

func (r *recorder) run(ctx context.Context, t core.Terminal) error {
	if err := r.add(recording.Record{
		Kind: recording.KindOpen, Cols: t.Cols, Rows: t.Rows,
		Meta: map[string]string{"terminal": t.Address},
	}); err != nil {
		return err
	}
	r.size = core.Size{Cols: t.Cols, Rows: t.Rows}
	failures := 0
	first := true
	for {
		started := time.Now()
		st, err := r.attach(ctx, t.Cols, t.Rows)
		if err != nil {
			if ctx.Err() != nil {
				return fmt.Errorf("interactive: record: %w", ctx.Err())
			}
			if errors.Is(err, ErrFinished) {
				return r.close(ctx)
			}
			if failures++; failures >= r.cfg.retries {
				return err
			}
			if err := r.pause(ctx); err != nil {
				return err
			}
			continue
		}
		if !first {
			if err := r.add(recording.Record{Kind: recording.KindGap, Why: "reattach"}); err != nil {
				_ = st.Close()
				return err
			}
			// The grid may have changed while detached, and the core
			// only announces a change it makes after the attach.
			if g := (core.Size{Cols: t.Cols, Rows: t.Rows}); g != r.size {
				if err := r.add(recording.Record{Kind: recording.KindSize, Cols: g.Cols, Rows: g.Rows}); err != nil {
					_ = st.Close()
					return err
				}
				r.size = g
			}
		}
		first = false
		got, err := r.pump(ctx, st)
		_ = st.Close()
		if got {
			failures = 0
		}
		if err != nil {
			return err
		}
		cur, err := r.s.fetch(ctx)
		if err != nil {
			return err
		}
		if !cur.Live() {
			return r.close(ctx)
		}
		t = *cur
		if !got {
			if failures++; failures >= r.cfg.retries {
				return fmt.Errorf("interactive: record: stream of %s keeps ending: %w", t.Address, io.ErrUnexpectedEOF)
			}
		}
		// A stream that gave output and then ended too soon (a core that
		// drops observers) must not turn this into a busy loop.
		if err := r.pauseSince(ctx, started); err != nil {
			return err
		}
	}
}

func (r *recorder) pause(ctx context.Context) error {
	return r.wait(ctx, r.cfg.retryDelay)
}

// pauseSince waits until the retry delay has passed since an attach began.
func (r *recorder) pauseSince(ctx context.Context, started time.Time) error {
	return r.wait(ctx, r.cfg.retryDelay-time.Since(started))
}

func (r *recorder) wait(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return fmt.Errorf("interactive: record: %w", ctx.Err())
	case <-t.C:
		return nil
	}
}

// pump copies one stream into the recording. It reports whether any chunk
// arrived, and returns nil when the core ended the stream.
func (r *recorder) pump(ctx context.Context, st chunkSource) (got bool, err error) {
	paints := 0
	for {
		ch, err := st.Next(ctx)
		if err != nil {
			if errors.Is(err, io.EOF) {
				return got, nil
			}
			return got, fmt.Errorf("interactive: record: %w", err)
		}
		got = true
		switch ch.Kind {
		case core.ChunkOutput:
			if ch.Repaint {
				// The first paint replaces nothing the recording
				// holds; a later one skipped output.
				if paints++; paints > 1 {
					if err := r.add(recording.Record{Kind: recording.KindGap, Why: "repaint"}); err != nil {
						return got, err
					}
				}
			}
			data := append([]byte(nil), ch.Data...)
			if err := r.add(recording.Record{Kind: recording.KindOutput, Data: data}); err != nil {
				return got, err
			}
		case core.ChunkResize, core.ChunkSizeControl:
			if err := r.add(recording.Record{Kind: recording.KindSize, Cols: ch.Size.Cols, Rows: ch.Size.Rows}); err != nil {
				return got, err
			}
			r.size = ch.Size
		}
	}
}

func (r *recorder) close(ctx context.Context) error {
	t, err := r.s.fetch(ctx)
	if err != nil {
		return err
	}
	return r.add(recording.Record{Kind: recording.KindClose, ExitCode: t.ExitCode, Reason: string(t.Reason)})
}
