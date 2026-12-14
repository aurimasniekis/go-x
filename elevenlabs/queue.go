package elevenlabs

import (
	"context"
	"sync"

	"github.com/aurimasniekis/go-x/speech"
)

// eventQueue hands recognition events from the reader goroutine to the one
// consumer. A partial replaces the partial before it, so a slow consumer only
// ever misses stale partials; finals are never dropped.
type eventQueue struct {
	mu     sync.Mutex
	items  []speech.Event
	closed bool
	err    error
	wake   chan struct{}
}

func newEventQueue() *eventQueue { return &eventQueue{wake: make(chan struct{}, 1)} }

func (q *eventQueue) signal() {
	select {
	case q.wake <- struct{}{}:
	default:
	}
}

func (q *eventQueue) push(ev speech.Event) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return
	}
	if n := len(q.items); ev.Kind == speech.Partial && n > 0 && q.items[n-1].Kind == speech.Partial {
		q.items[n-1] = ev
	} else {
		q.items = append(q.items, ev)
	}
	q.signal()
}

// close ends the queue after the events already queued; err, when set, is
// delivered after them. Only the first call counts.
func (q *eventQueue) close(err error) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.closed {
		return
	}
	q.closed, q.err = true, err
	q.signal()
}

// pop returns the next event; ok is false when the queue ended (err is its
// error, if any) or ctx is done.
func (q *eventQueue) pop(ctx context.Context) (ev speech.Event, ok bool, err error) {
	for {
		q.mu.Lock()
		if len(q.items) > 0 {
			ev = q.items[0]
			q.items = q.items[1:]
			q.mu.Unlock()
			return ev, true, nil
		}
		if q.closed {
			err = q.err
			q.err = nil
			q.mu.Unlock()
			return speech.Event{}, false, err
		}
		q.mu.Unlock()
		select {
		case <-q.wake:
		case <-ctx.Done():
			return speech.Event{}, false, nil
		}
	}
}
