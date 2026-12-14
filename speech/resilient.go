package speech

import (
	"context"
	"errors"
	"fmt"
	"iter"
	"log/slog"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/audio"
	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/speech/internal/mailbox"
)

// Defaults of [NewResilient].
const (
	// DefaultRetries is the number of failed attempts in a row [Resilient]
	// tolerates on one provider before it switches to the fallback.
	DefaultRetries = 5
	// DefaultReplayLimit is the most audio [Resilient] keeps for replay.
	DefaultReplayLimit = 5 * time.Minute
	// DefaultEventBuffer is the number of queued events after which a
	// [Resilient] stream stops reading its provider until the consumer
	// catches up.
	DefaultEventBuffer = 64
)

// defaultBackoff is the retry schedule of [Resilient]: 1, 2, 4, then 8
// seconds, without jitter.
func defaultBackoff() backoff.Policy {
	return backoff.Policy{Base: time.Second, Max: 8 * time.Second, Factor: 2}
}

// HealthChange reports that the provider behind a [Resilient] stream became
// unhealthy or recovered. It is reported once per change, not per failure.
type HealthChange struct {
	// Provider is the name of the affected provider.
	Provider string
	// Healthy is false when the provider started failing and true when it
	// delivered text again.
	Healthy bool
	// Fallback is true when Provider is the fallback recognizer.
	Fallback bool
	// Err is the failure for an unhealthy report, nil for a recovery.
	Err error
}

// Resilient is a [Recognizer] that keeps recognition going when its provider
// fails. It wraps a primary recognizer and an optional fallback:
//
//   - the provider is opened lazily, when the first audio arrives;
//   - a temporary failure is retried after a backoff wait (1, 2, 4, then 8
//     seconds by default); audio written while waiting is dropped, or kept
//     and replayed with [WithReplay];
//   - after [DefaultRetries] failures in a row, or at once on a fatal one
//     ([IsFatal]), the stream switches to the fallback; when that fails too,
//     Events yields an error wrapping [ErrExhausted] and the stream ends;
//   - any transcript after a failure counts as recovery and resets the count;
//   - [ErrSessionEnded] is a normal end: the next audio reconnects, and it
//     is neither counted nor shown to callers.
//
// Transient failures never reach the caller; use [WithHealth] to observe
// them. A Resilient is safe for concurrent use and keeps no state between
// streams: every stream starts on the primary. The streams it returns follow
// the contract of [RecognitionStream]; Events there also drops blank
// transcripts and coalesces partials.
type Resilient struct {
	primary  Recognizer
	fallback Recognizer
	cfg      resilientConfig
}

type resilientConfig struct {
	fallback    Recognizer
	retries     int
	policy      backoff.Policy
	rnd         func() float64
	clock       clock.Clock
	replay      bool
	replayLimit time.Duration
	health      func(HealthChange)
	usage       func(Usage)
	logger      *slog.Logger
	buffer      int
	err         error
}

// ResilientOption configures [NewResilient].
type ResilientOption func(*resilientConfig)

func (c *resilientConfig) fail(format string, args ...any) {
	if c.err == nil {
		c.err = fmt.Errorf("%w: %s", ErrInvalidOption, fmt.Sprintf(format, args...))
	}
}

// WithFallback sets the recognizer to switch to when the primary keeps
// failing or fails fatally. Default: none, so the stream ends with
// [ErrExhausted] instead.
func WithFallback(r Recognizer) ResilientOption {
	return func(c *resilientConfig) {
		if r == nil {
			c.fail("nil fallback")
			return
		}
		c.fallback = r
	}
}

// WithRetries sets how many failed attempts in a row are retried on one
// provider before giving up on it. Default [DefaultRetries]; 0 means switch
// on the first failure. A negative n is invalid.
func WithRetries(n int) ResilientOption {
	return func(c *resilientConfig) {
		if n < 0 {
			c.fail("negative retries %d", n)
			return
		}
		c.retries = n
	}
}

// WithBackoff sets the wait between retries. Default: 1, 2, 4, then 8
// seconds (base 1 s, factor 2, cap 8 s), without jitter.
// An invalid policy makes [NewResilient] fail.
func WithBackoff(p backoff.Policy) ResilientOption {
	return func(c *resilientConfig) {
		if err := p.Validate(); err != nil {
			c.fail("backoff: %v", err)
			return
		}
		c.policy = p
	}
}

// WithRand supplies the random source for backoff jitter, returning
// numbers in [0, 1). Default: the standard library's. It only matters when
// the policy has jitter.
func WithRand(rnd func() float64) ResilientOption {
	return func(c *resilientConfig) { c.rnd = rnd }
}

// WithClock sets the clock whose timers time the backoff waits. Default
// [clock.System]; tests pass a [*clock.Fake].
func WithClock(clk clock.Clock) ResilientOption {
	return func(c *resilientConfig) {
		if clk == nil {
			c.fail("nil clock")
			return
		}
		c.clock = clk
	}
}

// WithReplay keeps the audio written and replays it into every provider the
// stream (re)opens, instead of dropping audio while waiting. After a final
// transcript that carries word timings, the audio up to its last word end is
// dropped, because the provider has confirmed it; without word timings
// nothing is dropped except by [WithReplayLimit]. Use it for recordings such
// as voice notes, where the whole clip is written and then closed; for live
// calls leave it off.
// Default off. See [WithReplayLimit] for the bound.
func WithReplay(on bool) ResilientOption {
	return func(c *resilientConfig) { c.replay = on }
}

// WithReplayLimit bounds the audio kept for replay, and the audio held
// while a provider is still connecting; the oldest audio is dropped first.
// Default [DefaultReplayLimit]. A non-positive d is invalid.
func WithReplayLimit(d time.Duration) ResilientOption {
	return func(c *resilientConfig) {
		if d <= 0 {
			c.fail("non-positive replay limit %v", d)
			return
		}
		c.replayLimit = d
	}
}

// WithHealth sets a callback for provider health changes. It runs on the
// stream's background goroutine: it must return quickly and must not call
// the stream. Default: none.
func WithHealth(fn func(HealthChange)) ResilientOption {
	return func(c *resilientConfig) { c.health = fn }
}

// WithUsage sets a callback that receives the seconds of audio sent to the
// provider, as a [Usage] with [ServiceSTT], after every final transcript,
// when the stream switches to the fallback (attributed to the provider that
// failed) and when the stream ends. Replayed audio counts, because it is billed. It
// runs on the stream's background goroutine.
func WithUsage(fn func(Usage)) ResilientOption {
	return func(c *resilientConfig) { c.usage = fn }
}

// WithLogger sets the logger for failures and provider switches. Default:
// none (silent).
func WithLogger(l *slog.Logger) ResilientOption {
	return func(c *resilientConfig) { c.logger = l }
}

// WithEventBuffer sets how many events a stream queues before it stops
// reading the provider. Partials replace each other and never fill it up.
// Default [DefaultEventBuffer]; n must be positive.
func WithEventBuffer(n int) ResilientOption {
	return func(c *resilientConfig) {
		if n <= 0 {
			c.fail("non-positive event buffer %d", n)
			return
		}
		c.buffer = n
	}
}

// NewResilient returns a [Resilient] around primary. It returns an error
// wrapping [ErrInvalidOption] for a nil primary or an out-of-range option.
func NewResilient(primary Recognizer, opts ...ResilientOption) (*Resilient, error) {
	if primary == nil {
		return nil, fmt.Errorf("%w: nil primary recognizer", ErrInvalidOption)
	}
	cfg := resilientConfig{
		retries:     DefaultRetries,
		policy:      defaultBackoff(),
		clock:       clock.System(),
		replayLimit: DefaultReplayLimit,
		buffer:      DefaultEventBuffer,
	}
	for _, o := range opts {
		o(&cfg)
	}
	if cfg.err != nil {
		return nil, cfg.err
	}
	return &Resilient{primary: primary, fallback: cfg.fallback, cfg: cfg}, nil
}

// Name returns the primary's name, or "primary+fallback" with a fallback.
func (r *Resilient) Name() string {
	if r.fallback != nil {
		return r.primary.Name() + "+" + r.fallback.Name()
	}
	return r.primary.Name()
}

// Recognize returns a stream without connecting: the provider is opened
// when the first audio is written. ctx bounds the stream's background work;
// canceling it ends the stream. It never fails.
func (r *Resilient) Recognize(ctx context.Context) (RecognitionStream, error) {
	ctx, cancel := context.WithCancel(ctx)
	s := &resilientStream{
		r:      r,
		box:    mailbox.New[Event](r.cfg.buffer),
		cancel: cancel,
		done:   make(chan struct{}),
		wake:   make(chan struct{}, 1),
		wsem:   make(chan struct{}, 1),
	}
	go s.supervise(ctx)
	return s, nil
}

type resilientStream struct {
	r      *Resilient
	box    *mailbox.Box[Event]
	cancel context.CancelFunc
	done   chan struct{} // closed when the supervisor has exited
	wake   chan struct{} // signals demand to the supervisor
	meter  audio.Meter

	wsem chan struct{} // capacity 1: serializes Write, CloseSend and going live; taken before mu

	mu        sync.Mutex
	cur       RecognitionStream // live provider stream, or nil
	live      bool              // cur accepts writes directly
	waiting   bool              // in a backoff wait: audio is dropped
	demand    bool              // audio arrived and no provider is open
	demanded  bool              // any audio was ever written
	closeSent bool
	buf       []audio.PCM // pending or replay audio
	bufDur    time.Duration
	bufStart  time.Duration // stream offset of buf[0]
	origin    time.Duration // stream offset of the current provider session's time zero
	writeErr  error         // failure seen by Write for cur
	ended     bool
	endErr    error
}

func (s *resilientStream) log() *slog.Logger { return s.r.cfg.logger }

func (s *resilientStream) debug(msg string, args ...any) {
	if l := s.log(); l != nil {
		l.Debug(msg, args...)
	}
}

func (s *resilientStream) warn(msg string, args ...any) {
	if l := s.log(); l != nil {
		l.Warn(msg, args...)
	}
}

// endedErrLocked returns the error Write and CloseSend report once the
// stream is over, or nil while it is open.
func (s *resilientStream) endedErrLocked() error {
	switch {
	case !s.ended:
		return nil
	case s.endErr != nil:
		return s.endErr
	}
	return ErrClosed
}

// acquire takes the write slot, waiting for ctx at most: a Write blocked
// behind a slow provider is therefore cancellable.
func (s *resilientStream) acquire(ctx context.Context) error {
	select {
	case s.wsem <- struct{}{}:
		return nil
	case <-ctx.Done():
		return fmt.Errorf("speech: %w", ctx.Err())
	}
}

func (s *resilientStream) release() { <-s.wsem }

func (s *resilientStream) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// trimBufLocked drops the replay chunks that end at or before the stream
// offset upto: the provider has confirmed them.
func (s *resilientStream) trimBufLocked(upto time.Duration) {
	for len(s.buf) > 0 {
		d := s.buf[0].Duration()
		if s.bufStart+d > upto {
			return
		}
		s.bufDur -= d
		s.bufStart += d
		s.buf[0] = audio.PCM{}
		s.buf = s.buf[1:]
	}
}

func (s *resilientStream) appendBufLocked(p audio.PCM) {
	s.buf = append(s.buf, p)
	s.bufDur += p.Duration()
	for len(s.buf) > 1 && s.bufDur > s.r.cfg.replayLimit {
		d := s.buf[0].Duration()
		s.bufDur -= d
		s.bufStart += d
		s.buf[0] = audio.PCM{}
		s.buf = s.buf[1:]
	}
}

// Write implements [RecognitionStream]. While no provider is open it holds
// the audio (up to the replay limit) and wakes the connector; during a
// backoff wait it drops the audio unless replay is on. It returns an error
// only when the stream has ended ([ErrClosed], or the terminal error such
// as [ErrExhausted]) or ctx is done.
func (s *resilientStream) Write(ctx context.Context, p audio.PCM) error {
	if err := s.acquire(ctx); err != nil {
		return err
	}
	defer s.release()
	s.mu.Lock()
	if err := s.endedErrLocked(); err != nil {
		s.mu.Unlock()
		return err
	}
	if s.closeSent {
		s.mu.Unlock()
		return fmt.Errorf("%w: write after CloseSend", ErrClosed)
	}
	if len(p.Samples) == 0 {
		s.mu.Unlock()
		return nil
	}
	s.demanded = true
	if s.r.cfg.replay {
		s.appendBufLocked(p)
	}
	cur := s.cur
	if !s.live {
		if !s.waiting {
			if !s.r.cfg.replay {
				s.appendBufLocked(p)
			}
			s.demand = true
		}
		s.mu.Unlock()
		s.signal()
		return nil
	}
	s.mu.Unlock()
	if err := cur.Write(ctx, p); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("speech: %w", ctx.Err())
		}
		s.failCurrent(cur, err)
		return nil
	}
	s.meter.Add(p)
	return nil
}

// failCurrent records a write failure of in and closes it, which makes the
// supervisor's read loop end and handle the failure.
func (s *resilientStream) failCurrent(in RecognitionStream, err error) {
	s.mu.Lock()
	if s.cur != in || s.writeErr != nil {
		s.mu.Unlock()
		return
	}
	s.writeErr = err
	s.live = false
	s.mu.Unlock()
	_ = in.Close()
}

// CloseSend implements [RecognitionStream]. Without any audio written, the
// stream simply ends. While no provider is open the request is remembered
// and sent as soon as one is.
func (s *resilientStream) CloseSend(ctx context.Context) error {
	if err := s.acquire(ctx); err != nil {
		return err
	}
	defer s.release()
	s.mu.Lock()
	if err := s.endedErrLocked(); err != nil {
		s.mu.Unlock()
		return err
	}
	if s.closeSent {
		s.mu.Unlock()
		return nil
	}
	s.closeSent = true
	if !s.demanded {
		s.mu.Unlock()
		s.cancel() // nothing to flush: end cleanly without connecting
		return nil
	}
	cur, live := s.cur, s.live
	s.mu.Unlock()
	if !live {
		s.signal()
		return nil
	}
	if err := cur.CloseSend(ctx); err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("speech: %w", ctx.Err())
		}
		s.failCurrent(cur, err)
	}
	return nil
}

// Events implements [RecognitionStream]. It yields only transcripts: provider
// failures are retried or switched away from, and the single error that can
// appear is the terminal one ([ErrExhausted], or the context error of ctx).
func (s *resilientStream) Events(ctx context.Context) iter.Seq2[Event, error] {
	return func(yield func(Event, error) bool) {
		for {
			ev, ok, err := s.box.Pop(ctx)
			if !ok {
				if err != nil {
					yield(Event{}, err)
				}
				return
			}
			if !yield(ev, nil) {
				return
			}
		}
	}
}

// Close implements [RecognitionStream]. It cancels the background work, closes
// the open provider stream and waits for it to finish. Queued events can
// still be read afterwards.
func (s *resilientStream) Close() error {
	s.cancel()
	<-s.done
	return nil
}

// finish ends the stream: Write and CloseSend fail from now on and Events
// ends after the queued items with err.
func (s *resilientStream) finish(err error) {
	s.mu.Lock()
	cur := s.cur
	s.cur, s.live = nil, false
	if !s.ended {
		s.ended, s.endErr = true, err
	}
	s.mu.Unlock()
	if cur != nil {
		_ = cur.Close()
	}
	s.box.Close(err)
}

// lastWordEnd returns the latest end offset among words, or 0.
func lastWordEnd(words []Word) time.Duration {
	var end time.Duration
	for _, w := range words {
		end = max(end, w.End)
	}
	return end
}

func mergeEvents(last *Event, v Event) bool {
	switch {
	case last.Kind == Partial && v.Kind == Partial:
		*last = v
		return true
	case last.Kind == SpeechStarted && v.Kind == SpeechStarted:
		return true
	}
	return false
}

// run is the supervisor's state.
type run struct {
	rec       Recognizer
	fails     int
	fellBack  bool
	unhealthy bool // the last health report was unhealthy: report recovery on the next text
	reported  bool // the current provider's failure has been reported
}

func (s *resilientStream) supervise(ctx context.Context) {
	defer close(s.done)
	st := &run{rec: s.r.primary}
	var end error
	defer func() {
		s.reportUsage(st)
		s.finish(end)
	}()
	for {
		if !s.awaitDemand(ctx) {
			return
		}
		in, err := st.rec.Recognize(ctx)
		if err == nil {
			err = s.goLive(ctx, in)
			if err != nil {
				_ = in.Close()
			}
		}
		if err == nil {
			var closed bool
			closed, err = s.pump(ctx, st, in)
			if err == nil && closed {
				return
			}
		}
		if ctx.Err() != nil {
			return
		}
		if err == nil { // the provider ended without an error: a normal end
			continue
		}
		if !s.handleFailure(ctx, st, err) {
			end = fmt.Errorf("%w: %w", ErrExhausted, err)
			return
		}
	}
}

// awaitDemand blocks until audio (or CloseSend) needs a provider. It
// returns false when the stream is closed.
func (s *resilientStream) awaitDemand(ctx context.Context) bool {
	for {
		s.mu.Lock()
		if s.demand || (s.closeSent && s.demanded) {
			s.demand = false
			s.mu.Unlock()
			return true
		}
		s.mu.Unlock()
		select {
		case <-s.wake:
		case <-ctx.Done():
			return false
		}
	}
}

// goLive replays the held audio into in and then lets Write talk to it
// directly.
func (s *resilientStream) goLive(ctx context.Context, in RecognitionStream) error {
	if err := s.acquire(ctx); err != nil {
		return err
	}
	defer s.release()
	s.mu.Lock()
	pending := s.buf
	s.origin = s.bufStart // the new session's time zero is the first replayed chunk
	if !s.r.cfg.replay {
		s.buf, s.bufDur = nil, 0
		s.demand = false // everything that asked for a provider is delivered below
	}
	closeSent := s.closeSent
	s.mu.Unlock()
	for _, p := range pending {
		if err := in.Write(ctx, p); err != nil {
			return fmt.Errorf("replay audio: %w", err)
		}
		s.meter.Add(p)
	}
	if closeSent {
		if err := in.CloseSend(ctx); err != nil {
			return fmt.Errorf("close send: %w", err)
		}
	}
	s.mu.Lock()
	s.cur, s.live, s.writeErr = in, !closeSent, nil
	s.mu.Unlock()
	return nil
}

// pump delivers the events of in until it ends. It returns closed when the
// provider ended cleanly after CloseSend, and otherwise the failure that
// ended the session, or nil for a normal end.
func (s *resilientStream) pump(ctx context.Context, st *run, in RecognitionStream) (closed bool, err error) {
	var evErr error
	for ev, e := range in.Events(ctx) {
		if e != nil {
			evErr = e
			break
		}
		s.deliver(ctx, st, ev)
	}
	s.mu.Lock()
	if s.cur == in {
		s.cur, s.live = nil, false
	}
	werr, closeSent := s.writeErr, s.closeSent
	s.writeErr = nil
	s.mu.Unlock()
	_ = in.Close()
	switch {
	case evErr != nil:
		return false, evErr
	case werr != nil:
		return false, werr
	}
	return closeSent, nil
}

func (s *resilientStream) deliver(ctx context.Context, st *run, ev Event) {
	switch ev.Kind {
	case SpeechStarted:
		// carries no text: nothing to check
	case Partial, Final:
		if Blank(ev.Text) {
			return
		}
		st.fails = 0
		if st.unhealthy {
			st.unhealthy, st.reported = false, false
			s.health(st, nil)
		}
	}
	if ev.Kind == Final {
		s.mu.Lock()
		if !s.r.cfg.replay {
			s.buf, s.bufDur = nil, 0
		} else if end := lastWordEnd(ev.Words); end > 0 {
			// Keep the audio the provider has not confirmed: with the
			// whole clip written up front, later utterances are still in it.
			s.trimBufLocked(s.origin + end)
		}
		s.mu.Unlock()
		s.reportUsage(st)
	}
	s.box.Push(ctx, ev, mergeEvents)
}

func (s *resilientStream) health(st *run, err error) {
	if fn := s.r.cfg.health; fn != nil {
		fn(HealthChange{Provider: st.rec.Name(), Healthy: err == nil, Fallback: st.fellBack, Err: err})
	}
}

func (s *resilientStream) reportUsage(st *run) {
	fn := s.r.cfg.usage
	if fn == nil {
		return
	}
	if d := s.meter.Take(); d > 0 {
		fn(Usage{Service: ServiceSTT, Provider: st.rec.Name(), Unit: "seconds", Amount: d.Seconds()})
	}
}

// handleFailure applies the retry, fallback and give-up policy to err. It
// returns false when the stream is out of providers.
func (s *resilientStream) handleFailure(ctx context.Context, st *run, err error) bool {
	cfg := &s.r.cfg
	if errors.Is(err, ErrSessionEnded) {
		s.debug("speech: provider ended the session", "provider", st.rec.Name())
		return true
	}
	s.warn("speech: provider failed", "provider", st.rec.Name(), "error", err)
	if !st.reported {
		st.unhealthy, st.reported = true, true
		s.health(st, err)
	}
	s.requeue()
	if !IsFatal(err) {
		st.fails++
		if st.fails <= cfg.retries {
			s.wait(ctx, cfg.policy.Delay(st.fails, cfg.rnd))
			return true
		}
	}
	if !st.fellBack && cfg.fallback != nil {
		s.warn("speech: switching to the fallback", "from", st.rec.Name(), "to", cfg.fallback.Name())
		s.reportUsage(st) // audio sent so far was billed by the failed provider
		st.rec, st.fellBack, st.fails, st.reported = cfg.fallback, true, 0, false
		return true
	}
	return false
}

// requeue marks demand again when there is audio or a CloseSend waiting to
// be delivered to the next provider.
func (s *resilientStream) requeue() {
	s.mu.Lock()
	if s.closeSent || len(s.buf) > 0 {
		s.demand = true
	}
	s.mu.Unlock()
}

func (s *resilientStream) wait(ctx context.Context, d time.Duration) {
	s.mu.Lock()
	s.waiting = true
	s.mu.Unlock()
	select {
	case <-s.r.cfg.clock.After(d):
	case <-ctx.Done():
	}
	s.mu.Lock()
	s.waiting = false
	s.mu.Unlock()
}
