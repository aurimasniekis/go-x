package audio

import (
	"sync"
	"time"
)

// Meter counts the duration of audio that was sent, which is what streaming
// recognition is billed by. The zero value is ready to use. A Meter is safe
// for concurrent use.
type Meter struct {
	mu sync.Mutex
	d  time.Duration
}

// Add counts the duration of p.
func (m *Meter) Add(p PCM) {
	d := p.Duration()
	m.mu.Lock()
	m.d += d
	m.mu.Unlock()
}

// Take returns the duration counted since the last Take and resets the
// count, so each amount is reported exactly once.
func (m *Meter) Take() time.Duration {
	m.mu.Lock()
	defer m.mu.Unlock()
	d := m.d
	m.d = 0
	return d
}
