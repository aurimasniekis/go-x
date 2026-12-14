package sendqueue

import (
	"container/list"
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/backoff"
	"github.com/aurimasniekis/go-x/clock"
	"github.com/aurimasniekis/go-x/telegram" //nolint:staticcheck // the module's own subpackages stay on it until telegram/bot replaces it
)

// MaxRetries is how often one message is retried at most, whatever the
// reason (429, 5xx or transport failure).
const MaxRetries = 3

// MaxGlobalPause caps how long a global 429 (a call without a chat, or a
// 429 that looks global) pauses every chat, whatever retry_after says. A
// chat-level pause is not capped: it holds back only that chat.
const MaxGlobalPause = 5 * time.Minute

// retryDelay spaces the retries of 5xx answers and transport failures after
// the n-th attempt: 1, 2 and 4 seconds.
func retryDelay(attempt int) time.Duration {
	return backoff.Policy{Base: time.Second, Factor: 2, Max: 4 * time.Second}.Delay(attempt, nil)
}

func itemOf(e *list.Element) *item {
	it, _ := e.Value.(*item)

	return it
}

// SendFunc makes one Bot API call, or several (see [Take]). It runs on a
// queue goroutine with a context derived from the one given to [Queue.Run]
// and may be called again when the queue retries the message, so it must be
// safe to repeat.
type SendFunc func(ctx context.Context, c *telegram.Client) error

// Message is one queued Bot API call.
type Message struct {
	// ChatID is the chat the call writes to; 0 for a call without a chat
	// (answerCallbackQuery), which takes only a global token and is never
	// limited to one call in flight.
	ChatID int64
	// Group is set for a group, supergroup or channel (the per-minute group
	// bucket instead of the private-chat one). A negative ChatID counts as a
	// group whether it is set or not.
	Group bool
	// Priority is the class; required, one of Interactive to Bulk.
	Priority Priority
	// Key coalesces: a queued message with the same ChatID and Key is
	// replaced by this one, and the replaced message's Done gets
	// [ErrCoalesced]. A message already in flight is never replaced; the
	// newer one is queued after it. An empty Key never coalesces.
	Key string
	// Send makes the call; required.
	Send SendFunc
	// Done, when set, is called exactly once if Enqueue accepted the
	// message: with nil after Telegram accepted it, otherwise with an error
	// that matches [ErrBlocked], [ErrQueueFull], [ErrCoalesced] or
	// [ErrClosed], or wraps the failure of Send. It runs on a queue
	// goroutine or on the goroutine of a later Enqueue or SetBlocked call,
	// never under the queue's lock, so it may call back into the queue; it
	// should not block for long.
	Done func(error)
}

type item struct {
	msg      Message
	prio     Priority
	seq      uint64
	enq      time.Time
	attempts int
	notice   bool
	chat     *chatState
	chatEl   *list.Element // in chat.q[prio]
	globalEl *list.Element // in Queue.byClass[prio]
}

type coalesceKey struct {
	chat int64
	key  string
}

type chatState struct {
	id          int64
	group       bool
	q           [numClasses]list.List // of *item, oldest first
	n           int                   // queued items, the notice excluded
	notice      *item                 // the queued overflow notice, if any
	dropped     int                   // messages dropped since the last notice was sent
	b           *bucket               // nil for chat 0
	pausedUntil time.Time
	inflight    bool
	blocked     bool
}

func (c *chatState) queued() bool { return c.n > 0 || c.notice != nil }

// head is the most urgent, oldest queued item.
func (c *chatState) head() *item {
	var h *item

	for p := range numClasses {
		if e := c.q[p].Front(); e != nil {
			h = itemOf(e)

			break
		}
	}

	if c.notice != nil && (h == nil || before(c.notice, h)) {
		return c.notice
	}

	return h
}

func before(a, b *item) bool {
	if a.prio != b.prio {
		return a.prio < b.prio
	}

	return a.seq < b.seq
}

// effects are callbacks collected under the lock and run after it is
// released: Done functions, OnBlocked and the observer.
type effects []func()

func (e effects) run() {
	for _, f := range e {
		if f != nil {
			f()
		}
	}
}

// Queue is a flood-control-aware outbound queue for one bot. Create it with
// [New], start it with [Queue.Run].
//
// It keeps the bot inside Telegram's limits with a global token bucket and
// one per chat, sends the most urgent message first, keeps one call per chat
// in flight so a chat's messages go out in order, coalesces messages by key,
// pauses one chat or all chats on a 429, stops writing to a chat that
// blocked the bot and bounds its memory.
//
// A Queue is safe for concurrent use by multiple goroutines. Callbacks
// (Done, OnBlocked, the overflow builder and the observer) are never called
// while the queue's lock is held. A Queue runs once and cannot be reused.
type Queue struct {
	client   *telegram.Client
	clk      clock.Clock
	workers  int
	reserve  int // worker slots only Interactive messages may take
	wake     chan struct{}
	onBlock  func(int64)
	overflow func(int64, int) SendFunc
	observer func(Event)
	cfg      *config

	mu        sync.Mutex
	limits    Limits
	global    *bucket
	globalP   time.Time // global pause from a 429
	chats     map[int64]*chatState
	active    map[int64]*chatState // chats with queued items
	byClass   [numClasses]list.List
	keys      map[coalesceKey]*item
	total     int // queued items over every chat, notices excluded
	notices   int // queued overflow notices, capped at Limits.QueueTotal
	depth     [numClasses]int
	seq       uint64
	inflight  int
	running   bool
	closed    bool
	last429ID int64
	last429At time.Time
	wg        sync.WaitGroup
}

// New returns a Queue that sends through client; call [Queue.Run] to start
// it. It returns an error wrapping [ErrInvalidOption] for a nil client or an
// out-of-range option.
func New(client *telegram.Client, opts ...Option) (*Queue, error) {
	if client == nil {
		return nil, fmt.Errorf("%w: a client is required", ErrInvalidOption)
	}

	cfg := &config{limits: DefaultLimits(), workers: DefaultWorkers, clk: clock.System()}
	for _, o := range opts {
		o(cfg)
	}

	if cfg.err != nil {
		return nil, cfg.err
	}

	if err := cfg.limits.Validate(); err != nil {
		return nil, err
	}

	if cfg.overflow == nil {
		cfg.overflow = defaultOverflow
	}

	q := &Queue{
		client:   client,
		clk:      cfg.clk,
		workers:  cfg.workers,
		reserve:  cfg.workers / 4,
		wake:     make(chan struct{}, 1),
		onBlock:  cfg.onBlocked,
		overflow: cfg.overflow,
		observer: cfg.observer,
		cfg:      cfg,
		limits:   cfg.limits,
		chats:    map[int64]*chatState{},
		active:   map[int64]*chatState{},
		keys:     map[coalesceKey]*item{},
	}
	q.global = newBucket(cfg.limits.GlobalPerSecond, cfg.limits.GlobalPerSecond, q.clk.Now())

	return q, nil
}

func defaultOverflow(chatID int64, n int) SendFunc {
	word := "updates"
	if n == 1 {
		word = "update"
	}

	text := fmt.Sprintf("%d %s - open the app", n, word)

	return func(ctx context.Context, c *telegram.Client) error {
		_, err := c.SendMessage(ctx, &telegram.SendMessageParams{ChatID: chatID, Text: text})

		return err
	}
}

// ev collects an observer event to run after the lock is released.
func (q *Queue) ev(fx *effects, e Event) {
	if q.observer == nil {
		return
	}

	f := q.observer
	*fx = append(*fx, func() { f(e) })
}

// SetLimits changes the limits while running. New rates apply at once; new
// bounds apply to later Enqueue calls (messages already queued above a
// lowered bound drain normally). It returns an error wrapping
// [ErrInvalidOption] for invalid limits and changes nothing then.
func (q *Queue) SetLimits(l Limits) error {
	if err := l.Validate(); err != nil {
		return err
	}

	q.mu.Lock()
	defer q.mu.Unlock()

	now := q.clk.Now()
	q.limits = l
	q.global.set(l.GlobalPerSecond, l.GlobalPerSecond, now)

	for _, c := range q.chats {
		if c.b != nil {
			r, cp := q.chatRateLocked(c.group)
			c.b.set(r, cp, now)
		}
	}

	q.signal()

	return nil
}

// Limits returns the limits in force.
func (q *Queue) Limits() Limits {
	q.mu.Lock()
	defer q.mu.Unlock()

	return q.limits
}

func (q *Queue) chatRateLocked(group bool) (rate, capacity float64) {
	if group {
		return float64(q.limits.GroupPerMinute) / 60, float64(q.limits.GroupPerMinute)
	}

	return q.limits.ChatPerSecond, float64(q.limits.ChatBurst)
}

// SetBlocked marks a chat blocked or not, without calling the OnBlocked
// function. Blocking drops everything queued for the chat (their Done gets
// [ErrBlocked]) and makes [Queue.Enqueue] refuse the chat with [ErrBlocked];
// unblocking, for example when the user wrote to the bot again, lets it
// receive messages again. A chat ID of 0 is ignored. Use it at start to
// restore blocked chats the caller recorded.
func (q *Queue) SetBlocked(chatID int64, blocked bool) {
	if chatID == 0 {
		return
	}

	var fx effects

	q.mu.Lock()

	c := q.chats[chatID]

	switch {
	case blocked:
		if c == nil {
			c = q.chatLocked(chatID, false)
		}

		if !c.blocked {
			c.blocked = true
			q.dropChatLocked(&fx, c, ErrBlocked, EventDroppedBlocked)
		}
	case c != nil:
		c.blocked = false
	}

	q.mu.Unlock()
	fx.run()
}

// Blocked reports whether chatID is marked blocked.
func (q *Queue) Blocked(chatID int64) bool {
	q.mu.Lock()
	defer q.mu.Unlock()

	c := q.chats[chatID]

	return c != nil && c.blocked
}

// Len is the number of queued messages, overflow notices included.
// In-flight calls are not counted.
func (q *Queue) Len() int {
	q.mu.Lock()
	defer q.mu.Unlock()

	n := 0
	for _, d := range q.depth {
		n += d
	}

	return n
}

// Depth is the number of queued messages of one class, overflow notices
// (class [Normal]) included. It is 0 for an invalid class.
func (q *Queue) Depth(p Priority) int {
	if !p.valid() {
		return 0
	}

	q.mu.Lock()
	defer q.mu.Unlock()

	return q.depth[p.idx()]
}

// Enqueue queues m. It never blocks on the network. An error means m was not
// queued and its Done will not be called: [ErrInvalidMessage] for a missing
// Send or an invalid Priority, [ErrClosed] after the queue stopped,
// [ErrBlocked] for a blocked chat and [ErrQueueFull] when a bound is reached
// and m is not more urgent than anything queued (otherwise the oldest of the
// least urgent queued messages is dropped to make room, and its Done gets
// ErrQueueFull). A refused m is not counted as lost, so it gets no overflow
// notice. A chat that lost a queued message gets one overflow notice
// afterwards; at most [Limits].QueueTotal notices are queued at a time, and
// past that a loss goes unannounced.
func (q *Queue) Enqueue(m Message) error {
	if m.Send == nil {
		return fmt.Errorf("%w: no Send function", ErrInvalidMessage)
	}

	if !m.Priority.valid() {
		return fmt.Errorf("%w: invalid priority %d", ErrInvalidMessage, uint8(m.Priority))
	}

	// Telegram numbers private chats with positive IDs and groups,
	// supergroups and channels with negative ones, so the group bucket
	// applies to every one of them whatever the caller said.
	m.Group = m.Group || m.ChatID < 0

	var fx effects

	err := func() error {
		q.mu.Lock()
		defer q.mu.Unlock()

		if q.closed {
			return ErrClosed
		}

		c := q.chats[m.ChatID]
		if c != nil && c.blocked {
			return ErrBlocked
		}

		now := q.clk.Now()

		if c == nil {
			c = q.chatLocked(m.ChatID, m.Group)
		} else if c.group != m.Group && c.b != nil {
			c.group = m.Group
			r, cp := q.chatRateLocked(c.group)
			c.b.set(r, cp, now)
		}

		q.seq++
		it := &item{msg: m, prio: m.Priority, seq: q.seq, enq: now, chat: c}

		if m.Key != "" {
			k := coalesceKey{m.ChatID, m.Key}
			if old := q.keys[k]; old != nil {
				q.replaceLocked(old, it)
				q.keys[k] = it
				q.finish(&fx, old, ErrCoalesced, EventCoalesced)
				q.signal()

				return nil
			}
		}

		perChat := q.limits.QueuePerChat
		if m.ChatID == 0 {
			perChat = q.limits.QueueTotal
		}

		if c.n >= perChat && !q.makeRoomLocked(&fx, c, it, func(p int) *list.List { return &c.q[p] }) {
			return ErrQueueFull
		}

		if q.total >= q.limits.QueueTotal && !q.makeRoomLocked(&fx, c, it, func(p int) *list.List { return &q.byClass[p] }) {
			return ErrQueueFull
		}

		q.pushLocked(it, false)

		if m.Key != "" {
			q.keys[coalesceKey{m.ChatID, m.Key}] = it
		}

		q.signal()

		return nil
	}()

	fx.run()

	return err
}

// makeRoomLocked drops the oldest of the least urgent queued messages for
// it, or reports false when it is less urgent than all of them.
func (q *Queue) makeRoomLocked(fx *effects, c *chatState, it *item, lists func(p int) *list.List) bool {
	victim := lowest(lists)
	if victim == nil || victim.prio < it.prio {
		// The newcomer is refused, not lost: the caller still has it, so
		// no notice is queued for it.
		q.ev(fx, Event{Kind: EventDroppedFull, Priority: it.prio, ChatID: c.id})

		return false
	}

	q.unlinkLocked(victim)
	q.lostLocked(fx, victim.chat)
	q.finish(fx, victim, ErrQueueFull, EventDroppedFull)

	return true
}

// lowest returns the oldest item of the least urgent non-empty class.
func lowest(lists func(p int) *list.List) *item {
	for p := numClasses - 1; p >= 0; p-- {
		if e := lists(p).Front(); e != nil {
			return itemOf(e)
		}
	}

	return nil
}

// finish reports it as dropped with err and an event of kind k.
func (q *Queue) finish(fx *effects, it *item, err error, k EventKind) {
	q.ev(fx, Event{Kind: k, Priority: it.prio, ChatID: it.chat.id})

	if f := it.msg.Done; f != nil {
		*fx = append(*fx, func() { f(err) })
	}
}

func (q *Queue) chatLocked(id int64, group bool) *chatState {
	c := &chatState{id: id, group: group}
	if id != 0 {
		r, cp := q.chatRateLocked(group)
		c.b = newBucket(r, cp, q.clk.Now())
	}

	q.chats[id] = c

	return c
}

// pushLocked queues it at the back of its class (front for a retry).
func (q *Queue) pushLocked(it *item, front bool) {
	c := it.chat
	p := it.prio.idx()

	if front {
		it.chatEl = c.q[p].PushFront(it)
		it.globalEl = q.byClass[p].PushFront(it)
	} else {
		it.chatEl = c.q[p].PushBack(it)
		it.globalEl = q.byClass[p].PushBack(it)
	}

	c.n++
	q.total++
	q.depth[p]++
	q.active[c.id] = c
}

// replaceLocked puts it in old's place: the same position when the class is
// the same, else at the back of its class.
func (q *Queue) replaceLocked(old, it *item) {
	c := old.chat
	if old.prio == it.prio {
		p := it.prio.idx()
		it.seq = old.seq
		it.chatEl = c.q[p].InsertAfter(it, old.chatEl)
		it.globalEl = q.byClass[p].InsertAfter(it, old.globalEl)
		c.q[p].Remove(old.chatEl)
		q.byClass[p].Remove(old.globalEl)
		old.chatEl, old.globalEl = nil, nil

		return
	}

	q.unlinkLocked(old)
	q.pushLocked(it, false)
}

// unlinkLocked removes a queued item (not a notice) from every list.
func (q *Queue) unlinkLocked(it *item) {
	c := it.chat
	p := it.prio.idx()
	c.q[p].Remove(it.chatEl)
	q.byClass[p].Remove(it.globalEl)
	it.chatEl, it.globalEl = nil, nil
	c.n--
	q.total--
	q.depth[p]--

	if k := (coalesceKey{c.id, it.msg.Key}); it.msg.Key != "" && q.keys[k] == it {
		delete(q.keys, k)
	}

	if !c.queued() {
		delete(q.active, c.id)
	}
}

// lostLocked counts a message the chat won't get and makes sure it has an
// overflow notice queued.
func (q *Queue) lostLocked(fx *effects, c *chatState) {
	if c.id == 0 {
		return
	}

	if c.notice == nil && q.notices >= q.limits.QueueTotal {
		// Notices are bounded like messages; past the bound the loss goes
		// unannounced.
		return
	}

	c.dropped++

	if c.notice == nil {
		q.notices++
		q.seq++
		c.notice = &item{prio: Normal, seq: q.seq, enq: q.clk.Now(), notice: true, chat: c}
		q.depth[Normal.idx()]++
		q.active[c.id] = c
		q.ev(fx, Event{Kind: EventOverflowNotice, Priority: Normal, ChatID: c.id})
	}
}

// dropChatLocked drops everything queued for c.
func (q *Queue) dropChatLocked(fx *effects, c *chatState, err error, k EventKind) {
	for p := range numClasses {
		for e := c.q[p].Front(); e != nil; {
			next := e.Next()
			it := itemOf(e)
			q.unlinkLocked(it)
			q.finish(fx, it, err, k)
			e = next
		}
	}

	if c.notice != nil {
		q.ev(fx, Event{Kind: k, Priority: Normal, ChatID: c.id})
		q.depth[Normal.idx()]--
		q.notices--
		c.notice = nil
	}

	c.dropped = 0
	delete(q.active, c.id)
}

func (q *Queue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

// Run sends until ctx ends, then waits for the calls in flight (their
// context is canceled) and drops what is still queued; the Done of each
// gets [ErrClosed]. It returns nil on a normal stop.
//
// A Queue runs once: a second or concurrent call returns [ErrRunning], and a
// call after the queue stopped returns [ErrClosed]. After Run ended,
// [Queue.Enqueue] returns [ErrClosed]. Messages enqueued before Run starts
// wait for it.
func (q *Queue) Run(ctx context.Context) error {
	q.mu.Lock()

	if q.closed {
		q.mu.Unlock()

		return ErrClosed
	}

	if q.running {
		q.mu.Unlock()

		return ErrRunning
	}

	q.running = true
	sweepAt := q.clk.Now().Add(time.Minute)
	q.mu.Unlock()

	for {
		if ctx.Err() != nil {
			return q.shutdown()
		}

		q.mu.Lock()

		now := q.clk.Now()

		var next time.Time

		for q.inflight < q.workers {
			it, at := q.pickLocked(now, q.inflight >= q.workers-q.reserve)
			if it == nil {
				next = at

				break
			}

			q.dispatchLocked(ctx, it, now)
		}

		if !now.Before(sweepAt) {
			q.sweepLocked(now)
			sweepAt = now.Add(time.Minute)
		}

		var timer <-chan time.Time
		if !next.IsZero() && q.inflight < q.workers {
			timer = q.clk.After(next.Sub(now))
		}

		q.mu.Unlock()

		select {
		case <-ctx.Done():
			return q.shutdown()
		case <-q.wake:
		case <-timer:
		}
	}
}

func (q *Queue) shutdown() error {
	var fx effects

	q.mu.Lock()
	q.closed = true

	for _, c := range q.active {
		q.dropChatLocked(&fx, c, ErrClosed, EventDroppedShutdown)
	}

	q.mu.Unlock()
	fx.run()
	q.wg.Wait()

	return nil
}

// pickLocked returns the most urgent sendable item, or nil and when the next
// one may become sendable (zero: none queued, or every queued chat has a
// call in flight). With urgentOnly, only an Interactive head is sendable: the
// last worker slots are kept free for callback answers, because a multi-call
// SendFunc can sit in Take for seconds holding its slot.
func (q *Queue) pickLocked(now time.Time, urgentOnly bool) (*item, time.Time) {
	var best *item

	var next time.Time

	for _, c := range q.active {
		if c.inflight {
			continue
		}

		if urgentOnly {
			if h := c.head(); h == nil || h.prio != Interactive {
				continue
			}
		}

		r := c.pausedUntil
		if c.b != nil {
			r = later(r, c.b.readyAt(now))
		}

		if r.After(now) {
			if next.IsZero() || r.Before(next) {
				next = r
			}

			continue
		}

		if h := c.head(); h != nil && (best == nil || before(h, best)) {
			best = h
		}
	}

	g := later(q.global.readyAt(now), q.globalP)

	if best != nil {
		if g.After(now) {
			return nil, g
		}

		return best, time.Time{}
	}

	if !next.IsZero() && g.After(next) {
		next = g
	}

	return nil, next
}

func (q *Queue) dispatchLocked(ctx context.Context, it *item, now time.Time) {
	c := it.chat

	var fx effects

	if it.notice {
		n := c.dropped
		id := c.id
		build := q.overflow
		it.msg = Message{
			ChatID: id, Group: c.group, Priority: Normal,
			// Built when it is sent, outside the lock.
			Send: func(ctx context.Context, cl *telegram.Client) error { return build(id, n)(ctx, cl) },
		}
		c.notice = nil
		c.dropped = 0
		q.depth[Normal.idx()]--
		q.notices--

		if !c.queued() {
			delete(q.active, c.id)
		}
	} else {
		q.unlinkLocked(it)
	}

	if it.attempts == 0 {
		q.ev(&fx, Event{Kind: EventQueueWait, Priority: it.prio, ChatID: c.id, Wait: now.Sub(it.enq)})
	}

	it.attempts++
	q.global.take(now)

	if c.b != nil {
		c.b.take(now)
		c.inflight = true
	}

	q.inflight++
	q.wg.Add(1)

	// The observer must not run under the lock; hand the event to the
	// attempt goroutine.
	go q.attempt(ctx, it, fx)
}

func (q *Queue) attempt(ctx context.Context, it *item, fx effects) {
	defer q.wg.Done()

	fx.run()

	err := it.msg.Send(context.WithValue(ctx, takeKey{}, &taker{q: q, c: it.chat}), q.client)

	var out effects

	q.mu.Lock()
	q.finishLocked(ctx, &out, it, err)
	q.mu.Unlock()
	out.run()
	q.signal()
}

// finishLocked handles a call's outcome.
func (q *Queue) finishLocked(ctx context.Context, fx *effects, it *item, err error) {
	c := it.chat
	now := q.clk.Now()
	q.inflight--

	if c.b != nil {
		c.inflight = false
		c.b.settle(now)
	}

	done := func(e error) {
		if f := it.msg.Done; f != nil {
			*fx = append(*fx, func() { f(e) })
		}
	}
	ev := func(k EventKind) { q.ev(fx, Event{Kind: k, Priority: it.prio, ChatID: c.id}) }

	switch {
	case err == nil:
		ev(EventSent)
		done(nil)

		return
	case ctx.Err() != nil:
		ev(EventDroppedShutdown)
		done(fmt.Errorf("%w: %w", ErrClosed, err))

		return
	case errors.Is(err, telegram.ErrForbidden):
		ev(EventBlocked)
		done(fmt.Errorf("%w: %w", ErrBlocked, err))

		if c.id != 0 && !c.blocked {
			c.blocked = true
			q.dropChatLocked(fx, c, ErrBlocked, EventDroppedBlocked)

			if f := q.onBlock; f != nil {
				id := c.id
				*fx = append(*fx, func() { f(id) })
			}
		}

		return
	}

	var wait time.Duration

	if ra, ok := telegram.RetryAfter(err); ok {
		wait = max(ra, time.Second)

		global := c.id == 0 || (q.last429ID != c.id && !q.last429At.IsZero() && now.Sub(q.last429At) < time.Second)
		if global {
			wait = min(wait, MaxGlobalPause)
		}

		q.last429ID, q.last429At = c.id, now
		q.ev(fx, Event{Kind: EventRateLimited, Priority: it.prio, ChatID: c.id, Wait: wait, Global: global})

		if global {
			q.globalP = later(q.globalP, now.Add(wait))
		} else {
			c.pausedUntil = later(c.pausedUntil, now.Add(wait))
		}
	} else if retryable(err) {
		wait = retryDelay(it.attempts)
		c.pausedUntil = later(c.pausedUntil, now.Add(wait))
	}

	if wait == 0 || it.attempts > MaxRetries || c.blocked || q.closed {
		ev(EventFailed)

		if l := q.cfg.logger; l != nil {
			prio, attempts, msg := it.prio.String(), it.attempts, err.Error()
			*fx = append(*fx, func() { l.Warn("telegram send failed", "priority", prio, "attempts", attempts, "error", msg) })
		}

		done(err)

		return
	}

	// An overflow notice is requeued as a plain message of its class.
	it.notice = false

	if k := (coalesceKey{c.id, it.msg.Key}); it.msg.Key != "" {
		if _, newer := q.keys[k]; newer {
			q.ev(fx, Event{Kind: EventCoalesced, Priority: it.prio, ChatID: c.id})
			done(ErrCoalesced)

			return
		}

		q.keys[k] = it
	}

	q.pushLocked(it, true)
}

func later(a, b time.Time) time.Time {
	if b.After(a) {
		return b
	}

	return a
}

// retryable reports a failure that a later attempt may not hit: a transport
// failure or a 5xx answer.
func retryable(err error) bool {
	if _, ok := errors.AsType[*telegram.TransportError](err); ok {
		return true
	}

	e, ok := errors.AsType[*telegram.Error](err)

	return ok && e.Code >= http.StatusInternalServerError
}

// sweepLocked forgets idle chats whose state a fresh one would reproduce
// (bucket full, no pause, nothing queued).
func (q *Queue) sweepLocked(now time.Time) {
	for id, c := range q.chats {
		if id == 0 || c.queued() || c.inflight || c.blocked || c.dropped > 0 || c.pausedUntil.After(now) || (c.b != nil && !c.b.full(now)) {
			continue
		}

		delete(q.chats, id)
	}
}

type takeKey struct{}

type taker struct {
	q *Queue
	c *chatState
}

// Take pays for one more Bot API call inside a [SendFunc] that makes
// several: the dispatch of the message paid for the first call, so every
// further call of the same SendFunc calls Take before it. It waits until the
// chat's bucket and the global bucket each have a token and takes both, so a
// SendFunc never sends faster than the limits, however many calls it makes.
//
// It returns ctx's error if ctx ends while waiting, and an error wrapping
// [ErrInvalidMessage] when ctx does not come from a SendFunc run by a Queue.
// Take does not panic.
func Take(ctx context.Context) error {
	t, ok := ctx.Value(takeKey{}).(*taker)
	if !ok {
		return fmt.Errorf("%w: Take called outside a SendFunc", ErrInvalidMessage)
	}

	return t.take(ctx)
}

func (t *taker) take(ctx context.Context) error {
	q := t.q

	for {
		q.mu.Lock()

		now := q.clk.Now()
		ready := later(q.global.readyAt(now), q.globalP)

		if t.c.b != nil {
			ready = later(ready, t.c.b.readyAt(now))
		}

		if !ready.After(now) {
			q.global.take(now)

			if t.c.b != nil {
				t.c.b.take(now)
			}

			q.mu.Unlock()

			return nil
		}

		q.mu.Unlock()

		select {
		case <-ctx.Done():
			return fmt.Errorf("sendqueue: waiting for a send slot: %w", ctx.Err())
		case <-q.clk.After(ready.Sub(now)):
		}
	}
}
