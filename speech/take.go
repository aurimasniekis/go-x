package speech

import (
	"context"
	"fmt"
	"sync"
)

// Take is a line of speech whose audio may still be arriving. One goroutine
// (see [Fill]) appends chunks; any number of readers, such as a speaker, a
// subtitle view and a recorder, read at their own pace with [Take.Read] and
// wait for news with [Take.Changed]. All methods are safe for concurrent use;
// the zero value is not usable, create one with [NewTake].
//
// A Take ends exactly once: complete ([Take.Done] with nil), failed
// ([Take.Done] with an error) or cut short ([Take.Stop]). Audio already
// appended stays readable after it ends.
type Take struct {
	rate int

	mu      sync.Mutex
	samples []int16
	align   []Char
	text    []byte
	done    bool
	err     error
	stopped bool
	cancel  context.CancelFunc
	changed chan struct{} // closed and replaced on every update
}

// NewTake returns an empty take whose audio has the given sample rate;
// appended audio at another rate is converted. A non-positive rate selects
// 24 kHz, the usual output of speech synthesis.
func NewTake(rate int) *Take {
	if rate <= 0 {
		rate = 24000
	}
	return &Take{rate: rate, changed: make(chan struct{})}
}

// Rate returns the sample rate of the take's audio.
func (t *Take) Rate() int { return t.rate }

func (t *Take) notifyLocked() {
	close(t.changed)
	t.changed = make(chan struct{})
}

// AppendText records text that is being spoken, for [Line.Text] and
// [Take.Text]. It is ignored after the take has ended.
func (t *Take) AppendText(s string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done {
		return
	}
	t.text = append(t.text, s...)
	t.notifyLocked()
}

// Append adds a chunk of audio (converted to the take's rate) and its
// alignment. It is ignored after the take has ended.
func (t *Take) Append(c Chunk) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done {
		return
	}
	t.samples = append(t.samples, c.Audio.Resample(t.rate).Samples...)
	t.align = append(t.align, c.Align...)
	t.notifyLocked()
}

// Done ends the take: err nil means it is complete, otherwise it failed.
// Only the first call that ends the take counts; later calls, and calls
// after [Take.Stop], are ignored.
func (t *Take) Done(err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.finishLocked(err)
}

func (t *Take) finishLocked(err error) {
	if t.done {
		return
	}
	t.done, t.err = true, err
	t.notifyLocked()
}

// Stop cuts the take short, for example on barge-in: it ends with
// [ErrStopped] and cancels the work [Fill] is doing for it. It is
// idempotent and does nothing after the take has ended.
func (t *Take) Stop() {
	t.mu.Lock()
	if t.done {
		t.mu.Unlock()
		return
	}
	t.stopped = true
	t.finishLocked(ErrStopped)
	cancel := t.cancel
	t.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// setCancel registers the function [Take.Stop] calls; it runs it at once if
// the take was already stopped.
func (t *Take) setCancel(cancel context.CancelFunc) {
	t.mu.Lock()
	stopped := t.stopped
	t.cancel = cancel
	t.mu.Unlock()
	if stopped {
		cancel()
	}
}

// Changed returns a channel that is closed at the next update (audio, text
// or end). Fetch it before reading, so no update is missed:
//
//	for {
//		ch := take.Changed()
//		n := take.Read(pos, buf) // ... use buf[:n], pos += n
//		if take.Snapshot().Done && n == 0 { break }
//		<-ch
//	}
func (t *Take) Changed() <-chan struct{} {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.changed
}

// Len returns the number of samples appended so far.
func (t *Take) Len() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return len(t.samples)
}

// Read copies samples starting at index pos into dst and returns how many it
// copied: at most len(dst), and 0 when pos is at or beyond the end of what
// has arrived. A negative pos counts as 0.
func (t *Take) Read(pos int, dst []int16) int {
	t.mu.Lock()
	defer t.mu.Unlock()
	pos = max(pos, 0)
	if pos >= len(t.samples) {
		return 0
	}
	return copy(dst, t.samples[pos:])
}

// TakeState is a consistent view of a [Take].
type TakeState struct {
	// Samples is the number of samples that have arrived.
	Samples int
	// Text is the text recorded with [Take.AppendText].
	Text string
	// Done is true once the take has ended.
	Done bool
	// Err is why it ended: nil when complete, [ErrStopped] when cut short,
	// otherwise the failure given to [Take.Done].
	Err error
}

// Snapshot returns the take's current state.
func (t *Take) Snapshot() TakeState {
	t.mu.Lock()
	defer t.mu.Unlock()
	return TakeState{Samples: len(t.samples), Text: string(t.text), Done: t.done, Err: t.err}
}

// Finished waits until the take has ended or ctx is done, and returns
// everything that arrived as a [Line] (with alignment). The error is nil for
// a complete take, [ErrStopped] or the failure otherwise, in which case the
// line is the partial audio; for ctx it is ctx.Err() with a nil line.
func (t *Take) Finished(ctx context.Context) (*Line, error) {
	for {
		t.mu.Lock()
		if t.done {
			line := &Line{Text: string(t.text)}
			line.Audio.Rate = t.rate
			line.Audio.Samples = append([]int16(nil), t.samples...)
			if len(t.align) > 0 {
				line.Align = append([]Char(nil), t.align...)
			}
			err := t.err
			t.mu.Unlock()
			return line, err
		}
		ch := t.changed
		t.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return nil, fmt.Errorf("speech: %w", ctx.Err())
		}
	}
}

// Whole returns a complete take holding line, so a cached or whole-line
// synthesis result plays through the same [Pacer] as a streamed one.
func Whole(line *Line) *Take {
	rate := line.Audio.Rate
	t := NewTake(rate)
	t.text = append(t.text, line.Text...)
	t.samples = append(t.samples, line.Audio.Samples...)
	t.align = append(t.align, line.Align...)
	t.done = true
	return t
}

// Fill reads the audio of s into t until the stream ends and then ends t
// ([Take.Done]) with the stream's error, if any. It blocks, so run it in a
// goroutine next to the one writing text to s. [Take.Stop] cancels it: Fill
// then returns nil, and t ends with [ErrStopped]. Fill does not close s;
// the caller does, once Fill has returned. It returns the stream's error,
// or ctx's.
func Fill(ctx context.Context, t *Take, s SynthesisStream) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	t.setCancel(cancel)
	for c, err := range s.Chunks(ctx) {
		if err != nil {
			if t.Snapshot().Done {
				return nil
			}
			t.Done(err)
			return err
		}
		t.Append(c)
	}
	if err := ctx.Err(); err != nil && !t.Snapshot().Done {
		t.Done(err)
		return fmt.Errorf("speech: fill: %w", err)
	}
	t.Done(nil)
	return nil
}
