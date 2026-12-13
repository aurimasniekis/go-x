package recording

import (
	"bytes"
	"sync"
	"sync/atomic"
)

// DefaultViewerBuffer is the queue length of a [Viewer] subscribed with a
// buffer <= 0.
const DefaultViewerBuffer = 512

// Hub fans the records of live recordings out to viewers, keyed by a name
// of the caller's choosing (a run or session ID). Publishing never waits
// for a viewer: each viewer has a bounded queue, and a viewer whose queue
// is full misses the record and is marked lagged instead of slowing the
// recorder. A lagged viewer catches up from storage (see [Viewer]).
//
// The Hub moves records in memory only; transports such as WebSocket or
// HTTP streaming belong to the application.
//
// The zero value is ready to use. A Hub is safe for concurrent use and must
// not be copied after first use.
type Hub struct {
	mu   sync.Mutex
	runs map[string]map[*Viewer]struct{}
}

// Viewer is one subscription to a recording of a [Hub]. Records arrive on
// C in the order they were published. C is closed by [Viewer.Close] and
// [Hub.End].
//
// To show a recording without missing or repeating records, subscribe
// first, then read what is stored (after flushing the [Writer]) and
// remember the last sequence number shown; then take records from C,
// skipping those at or below it. When [Viewer.TakeLagged] reports true,
// read the stored records above the last one shown again before taking
// more from C.
//
// A Viewer is safe for concurrent use.
type Viewer struct {
	// C delivers the published records.
	C <-chan Record

	c      chan Record
	lagged atomic.Bool
	hub    *Hub
	run    string
	closed bool // guarded by hub.mu
}

// Subscribe registers a viewer of the recording named run, with a queue of
// buf records ([DefaultViewerBuffer] when buf <= 0). It receives the
// records published from now on.
func (h *Hub) Subscribe(run string, buf int) *Viewer {
	if buf <= 0 {
		buf = DefaultViewerBuffer
	}
	c := make(chan Record, buf)
	v := &Viewer{C: c, c: c, hub: h, run: run}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.runs == nil {
		h.runs = map[string]map[*Viewer]struct{}{}
	}
	if h.runs[run] == nil {
		h.runs[run] = map[*Viewer]struct{}{}
	}
	h.runs[run][v] = struct{}{}
	return v
}

// Publish hands records of the recording named run to its viewers without
// waiting: a viewer whose queue is full misses them and is marked lagged.
// Records with sequence number 0 (dropped by [Writer.Add]) are skipped.
// Publishing to a run without viewers does nothing.
//
// Publish copies each record's Data, so the caller may reuse its buffer
// afterwards. The viewers of a run share the copy: a viewer must not
// modify Data it receives. Meta and ExitCode are shared with the caller.
func (h *Hub) Publish(run string, recs ...Record) {
	h.mu.Lock()
	defer h.mu.Unlock()
	subs := h.runs[run]
	if len(subs) == 0 {
		return
	}
	for i := range recs {
		r := recs[i]
		if r.Seq == 0 {
			continue
		}
		r.Data = bytes.Clone(r.Data)
		for v := range subs {
			select {
			case v.c <- r:
			default:
				v.lagged.Store(true)
			}
		}
	}
}

// End unsubscribes every viewer of the recording named run and closes
// their channels, for example after its close record was published.
// Records still queued can be received before the channel reports closed.
func (h *Hub) End(run string) {
	h.mu.Lock()
	defer h.mu.Unlock()
	for v := range h.runs[run] {
		v.closeLocked()
	}
	delete(h.runs, run)
}

// Viewers returns how many viewers the recording named run has.
func (h *Hub) Viewers(run string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	return len(h.runs[run])
}

// Run returns the name of the recording the viewer follows.
func (v *Viewer) Run() string { return v.run }

// Lagged reports whether the viewer missed records because its queue was
// full.
func (v *Viewer) Lagged() bool { return v.lagged.Load() }

// TakeLagged reports whether the viewer missed records and clears the
// mark, so a viewer catches up from storage once per lag. Call it before
// reading storage: records missed during the read mark it again.
func (v *Viewer) TakeLagged() bool { return v.lagged.Swap(false) }

// Close unsubscribes the viewer and closes C. Calling it again does
// nothing.
func (v *Viewer) Close() {
	h := v.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	if v.closed {
		return
	}
	v.closeLocked()
	if subs := h.runs[v.run]; subs != nil {
		delete(subs, v)
		if len(subs) == 0 {
			delete(h.runs, v.run)
		}
	}
}

func (v *Viewer) closeLocked() {
	if !v.closed {
		v.closed = true
		close(v.c)
	}
}
