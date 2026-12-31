package wsserver

import (
	"context"
	"errors"
	"fmt"
	"sync"
)

// controlStreak is how many control messages in a row may pass while bulk
// data waits.
const controlStreak = 16

// errStopped reports a push to a queue that takes no more messages. Conn
// replaces it with the cause of the end.
var errStopped = errors.New("wsserver: send queue stopped")

type outbound struct {
	typ  MessageType
	data []byte
}

// lane is the queue of one priority.
type lane struct {
	items []outbound
	// count and bytes include the message being written.
	count, bytes       int
	maxCount, maxBytes int
	// blocked counts the Sends that wait, for their turn or for room.
	blocked int
	// turn lets one waiting sender at a time look for room.
	turn chan struct{}
	// space tells the sender whose turn it is that room was freed.
	space chan struct{}
}

func (l *lane) fits(n int) bool {
	return l.count < l.maxCount && n <= l.maxBytes-l.bytes
}

// sendQueue is the two-priority queue of a connection.
type sendQueue struct {
	// ready tells the writer that a message was queued.
	ready chan struct{}

	mu      sync.Mutex
	lanes   [2]lane
	streak  int
	stopped bool
}

type bounds struct{ messages, bytes int }

func newSendQueue(control, bulk bounds) *sendQueue {
	q := &sendQueue{ready: make(chan struct{}, 1)}
	for i, b := range []bounds{control, bulk} {
		q.lanes[i] = lane{
			maxCount: b.messages, maxBytes: b.bytes,
			turn: make(chan struct{}, 1), space: make(chan struct{}, 1),
		}
	}
	return q
}

// appendLocked queues a copy of data. q.mu must be held.
func (q *sendQueue) appendLocked(l *lane, typ MessageType, data []byte) {
	l.items = append(l.items, outbound{typ: typ, data: append([]byte(nil), data...)})
	l.count++
	l.bytes += len(data)
	notify(q.ready)
}

// tryPush queues the message if there is room and no sender waits.
func (q *sendQueue) tryPush(pr Priority, typ MessageType, data []byte) error {
	q.mu.Lock()
	defer q.mu.Unlock()
	l := &q.lanes[pr]
	switch {
	case q.stopped:
		return errStopped
	case len(data) > l.maxBytes:
		return ErrMessageTooLarge
	case l.blocked > 0 || !l.fits(len(data)):
		return ErrQueueFull
	}
	q.appendLocked(l, typ, data)
	return nil
}

// push queues the message, waiting for room. done unblocks it when the queue
// stops.
func (q *sendQueue) push(ctx context.Context, done <-chan struct{}, pr Priority, typ MessageType, data []byte) error {
	if err := q.tryPush(pr, typ, data); !errors.Is(err, ErrQueueFull) {
		return err
	}
	l := &q.lanes[pr]
	q.addBlocked(l, 1)
	defer q.addBlocked(l, -1)

	select {
	case l.turn <- struct{}{}:
	case <-done:
		return errStopped
	case <-ctx.Done():
		return fmt.Errorf("wsserver: send: %w", ctx.Err())
	}
	defer func() { <-l.turn }()

	for {
		q.mu.Lock()
		if q.stopped {
			q.mu.Unlock()
			return errStopped
		}
		if l.fits(len(data)) {
			q.appendLocked(l, typ, data)
			q.mu.Unlock()
			return nil
		}
		q.mu.Unlock()
		select {
		case <-l.space:
		case <-done:
			return errStopped
		case <-ctx.Done():
			return fmt.Errorf("wsserver: send: %w", ctx.Err())
		}
	}
}

func (q *sendQueue) addBlocked(l *lane, n int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	l.blocked += n
}

// pop takes the next message to write. Its room stays taken until release.
func (q *sendQueue) pop() (outbound, Priority, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	control, bulk := len(q.lanes[Control].items) > 0, len(q.lanes[Bulk].items) > 0
	var pr Priority
	switch {
	case control && (!bulk || q.streak < controlStreak):
		pr = Control
		if bulk {
			q.streak++
		} else {
			q.streak = 0
		}
	case bulk:
		pr = Bulk
		q.streak = 0
	default:
		return outbound{}, 0, false
	}
	l := &q.lanes[pr]
	m := l.items[0]
	l.items[0] = outbound{}
	l.items = l.items[1:]
	return m, pr, true
}

// release frees the room of a written message of n bytes.
func (q *sendQueue) release(pr Priority, n int) {
	q.mu.Lock()
	defer q.mu.Unlock()
	l := &q.lanes[pr]
	l.count--
	l.bytes -= n
	notify(l.space)
}

// stop refuses further messages and, with drop, discards the queued ones.
func (q *sendQueue) stop(drop bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	q.stopped = true
	if drop {
		for i := range q.lanes {
			q.lanes[i].items = nil
		}
	}
}

func (q *sendQueue) empty() bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	return len(q.lanes[Control].items) == 0 && len(q.lanes[Bulk].items) == 0
}

// notify puts a token into a one-slot channel unless one is already there.
func notify(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}
