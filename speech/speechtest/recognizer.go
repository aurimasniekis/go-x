package speechtest

import (
	"context"
	"fmt"
	"iter"
	"sync"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/speech"
	"github.com/aurimasniekis/go-x/speech/internal/mailbox"
)

// Step is one scripted occurrence in a [Session].
type Step struct {
	// Event is emitted when the step fires. Ignored when Err is set.
	Event speech.Event
	// Err, when set, fails the session instead: Events yields Err and ends,
	// and Write and CloseSend return it from then on. Use
	// [speech.ErrSessionEnded] for a normal end.
	Err error
	// AfterWrites makes the step wait until this many Write calls have been
	// received in the session (0: no wait).
	AfterWrites int
	// OnCloseSend makes the step wait for CloseSend.
	OnCloseSend bool
}

// Session scripts one [speech.RecognitionStream]. Steps fire in order, each
// as soon as its triggers are met. After CloseSend and the last step the
// event sequence ends cleanly.
type Session struct {
	// OpenErr, when set, makes Recognize fail with it; Steps are ignored.
	OpenErr error
	// Steps are the scripted events.
	Steps []Step
	// Gate, when non-nil, blocks every Write until a value is received from
	// it or it is closed, which makes backpressure testable.
	Gate <-chan struct{}
}

// Recognizer is a scripted [speech.Recognizer]. Every Recognize call plays
// the next [Session]; when they are used up it fails with an error wrapping
// [speech.ErrUnavailable]. It records everything written to it. Safe for
// concurrent use.
type Recognizer struct {
	name string

	mu       sync.Mutex
	sessions []Session
	opened   int
	audio    []audio.PCM
	sends    int
}

// NewRecognizer returns a Recognizer called name that plays sessions in
// order.
func NewRecognizer(name string, sessions ...Session) *Recognizer {
	return &Recognizer{name: name, sessions: sessions}
}

// Name returns the name given to [NewRecognizer].
func (r *Recognizer) Name() string { return r.name }

// Opened returns how many times Recognize was called, successful or not.
func (r *Recognizer) Opened() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.opened
}

// Audio returns every chunk written to any of its streams, in order.
func (r *Recognizer) Audio() []audio.PCM {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]audio.PCM(nil), r.audio...)
}

// CloseSends returns how many CloseSend calls its streams received.
func (r *Recognizer) CloseSends() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.sends
}

// Recognize starts the next scripted session.
func (r *Recognizer) Recognize(context.Context) (speech.RecognitionStream, error) {
	r.mu.Lock()
	r.opened++
	if len(r.sessions) == 0 {
		r.mu.Unlock()
		return nil, fmt.Errorf("speechtest: no scripted session left for %q: %w", r.name, speech.ErrUnavailable)
	}
	sess := r.sessions[0]
	r.sessions = r.sessions[1:]
	r.mu.Unlock()
	if sess.OpenErr != nil {
		return nil, sess.OpenErr
	}
	s := &stream{r: r, sess: sess, box: mailbox.New[speech.Event](len(sess.Steps) + 1)}
	s.mu.Lock()
	s.fireLocked()
	s.mu.Unlock()
	return s, nil
}

type stream struct {
	r    *Recognizer
	sess Session
	box  *mailbox.Box[speech.Event]

	mu        sync.Mutex
	next      int
	writes    int
	closeSent bool
	failed    error
	closed    bool
}

// fireLocked emits every step whose triggers are met and ends the session
// when it is over. The caller holds s.mu.
func (s *stream) fireLocked() {
	for s.failed == nil && !s.closed && s.next < len(s.sess.Steps) {
		st := s.sess.Steps[s.next]
		if s.writes < st.AfterWrites || (st.OnCloseSend && !s.closeSent) {
			break
		}
		s.next++
		if st.Err != nil {
			s.failed = st.Err
			s.box.Close(st.Err)
			return
		}
		s.box.Offer(st.Event) // sized for every step: never full
	}
	if s.failed == nil && s.closeSent && s.next >= len(s.sess.Steps) {
		s.box.Close(nil)
	}
}

// Write records the audio and fires the steps waiting for it.
func (s *stream) Write(ctx context.Context, p audio.PCM) error {
	if g := s.sess.Gate; g != nil {
		select {
		case <-g:
		case <-ctx.Done():
			return fmt.Errorf("speechtest: %w", ctx.Err())
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.closed || s.closeSent:
		return speech.ErrClosed
	case s.failed != nil:
		return s.failed
	}
	s.r.mu.Lock()
	s.r.audio = append(s.r.audio, p)
	s.r.mu.Unlock()
	s.writes++
	s.fireLocked()
	return nil
}

// CloseSend records the end of the audio and fires the steps waiting for it.
func (s *stream) CloseSend(context.Context) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.closed:
		return speech.ErrClosed
	case s.failed != nil:
		return s.failed
	case s.closeSent:
		return nil
	}
	s.closeSent = true
	s.r.mu.Lock()
	s.r.sends++
	s.r.mu.Unlock()
	s.fireLocked()
	return nil
}

// Events yields the scripted events.
func (s *stream) Events(ctx context.Context) iter.Seq2[speech.Event, error] {
	return func(yield func(speech.Event, error) bool) {
		for {
			ev, ok, err := s.box.Pop(ctx)
			if !ok {
				if err != nil {
					yield(speech.Event{}, err)
				}
				return
			}
			if !yield(ev, nil) {
				return
			}
		}
	}
}

// Close ends the session.
func (s *stream) Close() error {
	s.mu.Lock()
	s.closed = true
	s.mu.Unlock()
	s.box.Close(nil)
	return nil
}
