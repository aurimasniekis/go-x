package core

import (
	"context"
	"fmt"
	"io"
	"sync"

	"github.com/aurimasniekis/go-x/herdr/core/internal/wire"
)

// maxQueued bounds the DATA bytes buffered for one stream channel. The core
// sends at most its credit window (256 KiB) ahead of what was consumed, so
// only a misbehaving core reaches it.
const maxQueued = 8 << 20

// frameCost is what each queued frame counts for besides its payload.
const frameCost = 16

type item struct {
	kind    byte
	payload []byte
}

// channel buffers the frames of one stream channel between the reader
// goroutine, which pushes without blocking, and one consumer.
type channel struct {
	c  *Client
	id uint32

	mu      sync.Mutex
	items   []item
	queued  int
	ended   bool   // CLOSE arrived, or the connection ended
	reason  []byte // the CLOSE payload from the core
	err     error  // why it ended, when not by CLOSE
	closing bool   // this side sent CLOSE
	signal  chan struct{}
}

func newChannel(c *Client, id uint32) *channel {
	return &channel{c: c, id: id, signal: make(chan struct{}, 1)}
}

func (ch *channel) notify() {
	select {
	case ch.signal <- struct{}{}:
	default:
	}
}

// push queues a frame from the core. It never blocks.
func (ch *channel) push(f wire.Frame) error {
	ch.mu.Lock()
	if ch.ended {
		ch.mu.Unlock()
		return nil
	}
	if f.Kind == wire.Close {
		ch.ended = true
		ch.reason = f.Payload
		ch.mu.Unlock()
		ch.c.dropChannel(ch.id)
		ch.notify()
		return nil
	}
	if ch.closing {
		ch.mu.Unlock()
		return nil
	}
	// Every frame counts, empty and control frames too, so a core cannot
	// grow the queue with them.
	ch.queued += len(f.Payload) + frameCost
	if ch.queued > maxQueued {
		ch.ended = true
		err := fmt.Errorf("core: %w: stream sent past its credit", ErrProtocol)
		ch.err = err
		ch.items = nil
		ch.mu.Unlock()
		ch.c.dropChannel(ch.id)
		ch.c.goWrite(ch.id, wire.Close, nil)
		ch.notify()
		return err
	}
	ch.items = append(ch.items, item{kind: f.Kind, payload: f.Payload})
	ch.mu.Unlock()
	ch.notify()
	return nil
}

// end ends the channel because the connection ended.
func (ch *channel) end(reason []byte, err error) {
	ch.mu.Lock()
	if !ch.ended {
		ch.ended = true
		ch.reason = reason
		ch.err = err
	}
	ch.mu.Unlock()
	ch.notify()
}

// next returns the next queued frame. At the end it returns io.EOF after a
// CLOSE from the core, ErrClosed after a local close, or the connection's
// error.
func (ch *channel) next(ctx context.Context) (item, error) {
	for {
		ch.mu.Lock()
		if ch.closing {
			ch.mu.Unlock()
			return item{}, ErrClosed
		}
		if len(ch.items) > 0 {
			it := ch.items[0]
			ch.items[0] = item{}
			ch.items = ch.items[1:]
			ch.queued -= len(it.payload) + frameCost
			ch.mu.Unlock()
			return it, nil
		}
		if ch.ended {
			err := ch.err
			ch.mu.Unlock()
			if err == nil {
				return item{}, io.EOF
			}
			return item{}, err
		}
		ch.mu.Unlock()
		select {
		case <-ch.signal:
		case <-ctx.Done():
			return item{}, ctx.Err() //nolint:wrapcheck // callers wrap with their method name
		}
	}
}

// endReason returns the payload of the core's CLOSE, and false unless the
// core ended the channel.
func (ch *channel) endReason() ([]byte, bool) {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if !ch.ended || ch.err != nil {
		return nil, false
	}
	return ch.reason, true
}

// credit returns n consumed bytes to the core.
func (ch *channel) credit(n int) {
	if n <= 0 {
		return
	}
	ch.mu.Lock()
	skip := ch.ended || ch.closing
	ch.mu.Unlock()
	if !skip {
		// Queued, not awaited, so Next honors its context even when the
		// core has stopped reading.
		ch.c.goWrite(ch.id, wire.Credit, wire.U32(uint32(n)))
	}
}

// send writes a control or input frame on the channel. At the end it
// returns ErrClosed after a local close, ErrStreamEnded (with
// io.ErrClosedPipe) after a CLOSE from the core, or the connection's
// error.
func (ch *channel) send(kind byte, payload []byte) error {
	ch.mu.Lock()
	closing, ended, err := ch.closing, ch.ended, ch.err
	ch.mu.Unlock()
	switch {
	case closing:
		return ErrClosed
	case ended && err != nil:
		return err
	case ended:
		return fmt.Errorf("core: stream: %w: %w", ErrStreamEnded, io.ErrClosedPipe)
	}
	return ch.c.writeFrame(ch.id, kind, payload)
}

// close sends CLOSE and stops delivery; the core's empty CLOSE that
// acknowledges it is dropped by the reader. It is idempotent.
func (ch *channel) close() error {
	ch.mu.Lock()
	if ch.closing || ch.ended {
		ch.closing = true
		ch.mu.Unlock()
		ch.notify()
		return nil
	}
	ch.closing = true
	ch.items = nil
	ch.mu.Unlock()
	ch.notify()
	ch.c.goWrite(ch.id, wire.Close, nil)
	return nil
}

// closeLocal is close from the reader goroutine: the write happens in the
// background.
func (ch *channel) closeLocal() {
	ch.mu.Lock()
	if ch.closing || ch.ended {
		ch.mu.Unlock()
		return
	}
	ch.closing = true
	ch.items = nil
	ch.mu.Unlock()
	ch.c.goWrite(ch.id, wire.Close, nil)
}

func (c *Client) dropChannel(id uint32) {
	c.mu.Lock()
	delete(c.chans, id)
	c.mu.Unlock()
}

// isClosing reports whether this side closed the channel.
func (ch *channel) isClosing() bool {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	return ch.closing
}
