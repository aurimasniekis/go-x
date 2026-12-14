package pubsub

import "sync"

// Option configures a [Bus] created by [New].
type Option func(*config)

// config holds the settings collected from [Option] values.
type config struct {
	observer func(topic string, dropped bool)
}

// Bus is an in-process publish/subscribe bus carrying values of type T.
// Publishing never blocks; see the package documentation.
//
// A Bus is safe for concurrent use. The zero value is ready to use.
type Bus[T any] struct {
	mu       sync.RWMutex
	subs     map[*Sub[T]]struct{}
	observer func(topic string, dropped bool)
}

// New returns an empty Bus. Options with a nil function are ignored.
func New[T any](opts ...Option) *Bus[T] {
	var cfg config
	for _, o := range opts {
		if o != nil {
			o(&cfg)
		}
	}
	return &Bus[T]{observer: cfg.observer}
}

// WithObserver sets a function called once per delivery attempt (a
// subscriber that matched the topic; dropped is true when its queue was
// full), after the bus lock is released, from the publishing goroutine.
// Use it for metrics. The default is none.
func WithObserver(fn func(topic string, dropped bool)) Option {
	return func(c *config) { c.observer = fn }
}

// Sub is one subscription. It is safe for concurrent use.
type Sub[T any] struct {
	bus    *Bus[T]
	ch     chan T
	topics map[string]struct{} // nil: every topic
	closed bool                // guarded by bus.mu
	drops  atomicCounter
}

// Subscribe registers a subscriber whose queue holds up to buffer events
// (a negative buffer is treated as 0, which drops every event not already
// awaited by a receiver). With no topics the subscriber receives every
// topic; otherwise only the listed ones. Call [Sub.Close] when done.
func (b *Bus[T]) Subscribe(buffer int, topics ...string) *Sub[T] {
	if buffer < 0 {
		buffer = 0
	}
	s := &Sub[T]{bus: b, ch: make(chan T, buffer)}
	if len(topics) > 0 {
		s.topics = make(map[string]struct{}, len(topics))
		for _, t := range topics {
			s.topics[t] = struct{}{}
		}
	}
	b.mu.Lock()
	if b.subs == nil {
		b.subs = make(map[*Sub[T]]struct{})
	}
	b.subs[s] = struct{}{}
	b.mu.Unlock()
	return s
}

// Publish offers v to every subscriber of topic without blocking. A
// subscriber with a full queue misses the event and its [Sub.Dropped]
// counter grows. Publish on a nil or empty bus is a no-op.
func (b *Bus[T]) Publish(topic string, v T) {
	if b == nil {
		return
	}
	var drops []bool
	b.mu.RLock()
	obs := b.observer
	for s := range b.subs {
		if s.topics != nil {
			if _, ok := s.topics[topic]; !ok {
				continue
			}
		}
		dropped := false
		select {
		case s.ch <- v:
		default:
			s.drops.add()
			dropped = true
		}
		if obs != nil {
			drops = append(drops, dropped)
		}
	}
	b.mu.RUnlock()
	for _, d := range drops {
		obs(topic, d)
	}
}

// C returns the channel events arrive on. It is closed by [Sub.Close].
func (s *Sub[T]) C() <-chan T { return s.ch }

// Dropped returns how many events were discarded because the queue was full.
func (s *Sub[T]) Dropped() uint64 { return s.drops.load() }

// Close unsubscribes and closes the channel returned by [Sub.C]. Events
// already queued can still be read. Close is idempotent, and a no-op on a
// nil Sub or a zero-value Sub that did not come from [Bus.Subscribe].
func (s *Sub[T]) Close() {
	if s == nil || s.bus == nil {
		return
	}
	b := s.bus
	b.mu.Lock()
	defer b.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	delete(b.subs, s)
	close(s.ch)
}
