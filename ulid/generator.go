package ulid

import (
	"container/list"
	"sync"
	"time"
)

// maxTracked bounds how many recently used milliseconds a Generator
// remembers (least recently used ones are forgotten first). Monotonicity holds within each remembered millisecond.
const maxTracked = 4096

// Generator issues ULIDs that strictly increase within each millisecond,
// in creation order.
//
// For every recently used millisecond (the last 4096 distinct ones) it
// remembers the newest ULID. The next ULID in that millisecond adds a
// random step between 1 and 256 to the 80-bit random part, so it is larger
// but not guessable by adding one. The first ULID of a millisecond gets
// fresh randomness with its top bit cleared, which leaves room for 2^71
// steps, so the sequence cannot overflow in practice.
//
// Because each millisecond is tracked separately, ULIDs stay ordered even
// when callers interleave times, for example a frozen test clock and the
// real one, or [Generator.NewAt] with timestamps taken from records.
//
// The zero Generator is ready to use: it reads the system clock and
// crypto/rand. A Generator is safe for concurrent use and must not be
// copied after first use.
type Generator struct {
	clock   func() time.Time
	entropy func([]byte)

	mu      sync.Mutex
	scratch [Len - 6]byte            // entropy buffer; lives in g so it never escapes per call
	last    map[uint64]*list.Element // newest ULID per tracked millisecond
	order   list.List                // tracked milliseconds, most recently used at the front
}

// entry is the value of an element of Generator.order.
type entry struct {
	ms uint64
	u  ULID
}

// Option configures a Generator.
type Option func(*Generator)

// WithClock sets the function a Generator uses for the current time in
// [Generator.New] and [NewIDWith]. The default is [time.Now].
func WithClock(now func() time.Time) Option {
	return func(g *Generator) { g.clock = now }
}

// WithEntropy sets the function a Generator uses to fill random bytes. It
// must fill the whole slice and cannot fail. The default reads
// crypto/rand. Inject a deterministic source only in tests: predictable
// ULIDs are guessable.
func WithEntropy(fill func([]byte)) Option {
	return func(g *Generator) { g.entropy = fill }
}

// NewGenerator returns a Generator configured with opts. Nil options are
// ignored.
func NewGenerator(opts ...Option) *Generator {
	g := &Generator{}
	for _, opt := range opts {
		if opt != nil {
			opt(g)
		}
	}
	return g
}

// New returns a ULID for the generator's current time.
func (g *Generator) New() ULID {
	return g.NewAt(g.now())
}

// NewAt returns a ULID whose time component is t. ULIDs with the same
// millisecond strictly increase in the order they are created, while that
// millisecond is among the 4096 most recently used.
//
// NewAt panics if t is before the Unix epoch or after [MaxTimestamp]
// (year 10889): such a time is a programming error.
func (g *Generator) NewAt(t time.Time) ULID {
	ms := timestamp(t)

	g.mu.Lock()
	defer g.mu.Unlock()

	if el, seen := g.last[ms]; seen {
		e := el.Value.(*entry) //nolint:forcetypeassert,errcheck // only *entry is ever stored
		g.step(&e.u)
		g.order.MoveToFront(el)
		return e.u
	}
	var u ULID
	u.setTime(ms)
	g.fill(g.scratch[:])
	copy(u[6:], g.scratch[:])
	u[6] &= 0x7f // headroom: the sequence never overflows in practice
	g.track(ms, u)
	return u
}

func (g *Generator) now() time.Time {
	if g.clock != nil {
		return g.clock()
	}
	return time.Now()
}

func (g *Generator) fill(b []byte) {
	if g.entropy != nil {
		g.entropy(b)
		return
	}
	randomRead(b)
}

// step adds a random value in [1, 256] to the 80-bit random part. The
// caller holds g.mu.
func (g *Generator) step(u *ULID) {
	g.fill(g.scratch[:1])
	carry := uint16(g.scratch[0]) + 1
	for i := Len - 1; i >= 6 && carry > 0; i-- {
		sum := uint16(u[i]) + carry
		u[i] = byte(sum)
		carry = sum >> 8
	}
}

// track remembers ms with its newest ULID u, evicting the least recently
// used millisecond when full. The caller holds g.mu.
func (g *Generator) track(ms uint64, u ULID) {
	if g.last == nil {
		g.last = make(map[uint64]*list.Element)
	}
	if g.order.Len() >= maxTracked {
		oldest := g.order.Back()
		delete(g.last, oldest.Value.(*entry).ms) //nolint:forcetypeassert,errcheck // only *entry is ever stored
		g.order.Remove(oldest)
	}
	g.last[ms] = g.order.PushFront(&entry{ms: ms, u: u})
}
