package credential

import (
	"context"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// The default cooldowns of a [Pool].
const (
	// DefaultRefusedCooldown follows an upstream 401.
	DefaultRefusedCooldown = 5 * time.Minute
	// DefaultRateLimitCooldown follows an upstream 429.
	DefaultRateLimitCooldown = time.Minute
	// DefaultFailureCooldown follows a provider that gave no material.
	DefaultFailureCooldown = 10 * time.Second
)

// Strategy says which member of a [Pool] serves the next request. Every
// strategy passes over members that are cooling down. The zero Strategy is
// [Ordered].
type Strategy uint8

const (
	// Ordered takes the first member of the list, so that later ones are
	// fallbacks.
	Ordered Strategy = iota
	// RoundRobin takes the members in turn.
	RoundRobin
	// LeastRecentlyUsed takes the member chosen longest ago, never chosen ones
	// first, in the order of the list.
	LeastRecentlyUsed
)

// Member is one credential of a [Pool].
type Member struct {
	Name     string // unique in the pool; safe to log, as it appears in audit events and stats
	Provider Provider
}

// PoolOption configures a [Pool].
type PoolOption func(*poolConfig)

type poolConfig struct {
	strategy  Strategy
	cooldowns map[int]time.Duration
	failure   time.Duration
}

// WithStrategy sets how a member is chosen. The default is [Ordered].
func WithStrategy(s Strategy) PoolOption {
	return func(c *poolConfig) { c.strategy = s }
}

// WithCooldown sets how long a member rests after the upstream answered status,
// from 400 to 599, to a request that carried it. Zero means the status does not
// cool a member down. The defaults are [DefaultRefusedCooldown] for 401 and
// [DefaultRateLimitCooldown] for 429; other statuses change nothing.
func WithCooldown(status int, d time.Duration) PoolOption {
	return func(c *poolConfig) { c.cooldowns[status] = d }
}

// WithFailureCooldown sets how long a member rests after its provider gave no
// usable material. The default is [DefaultFailureCooldown]; zero means none.
func WithFailureCooldown(d time.Duration) PoolOption {
	return func(c *poolConfig) { c.failure = d }
}

// Pool is several credentials behind one reference: set it as [Binding.Pool]
// instead of a provider. Each request gets one member, chosen by the
// [Strategy]. A member the upstream refused (401) or limited (429) cools down,
// and later requests take others; the refused request is not sent again. When
// no member can serve, [Broker.Attach] refuses with [ErrPoolExhausted].
//
// A member has no tenant and no hosts: those are the binding's. A Pool belongs
// to the first tenant and host list it is bound with, and no other binding may
// use it with different ones.
//
// Cooldowns and counts live in the Pool, so passing the same one to
// [Broker.Replace] keeps them and a new one starts without. They are in memory,
// of this process only. Create it with [NewPool]; the zero Pool has no members
// and cannot be bound. It is safe for concurrent use and must not be copied.
type Pool struct {
	config  poolConfig
	members []*member
	owner   atomic.Pointer[poolOwner]

	mu   sync.Mutex // guards next, seq and the state of the members
	next int        // where RoundRobin looks first
	seq  uint64     // counts choices, for LeastRecentlyUsed
}

// poolOwner is what a pool is bound to for good.
type poolOwner struct{ tenant, hosts string }

type member struct {
	name  string
	entry *entry // the provider and its refresh state

	// Guarded by Pool.mu.
	used   uint64 // Pool.seq when last chosen
	until  time.Time
	chosen uint64
	cooled uint64
	failed uint64
}

// NewPool returns a Pool of members, which are copied. It returns an error
// wrapping [ErrInvalidBinding] without members, or for a member without a name
// or provider, with a name longer than 256 bytes or a name used twice; and one
// wrapping [ErrInvalidOption] for an unknown strategy, a cooldown status
// outside 400 to 599 or a negative duration.
func NewPool(members []Member, opts ...PoolOption) (*Pool, error) {
	p := &Pool{config: poolConfig{
		cooldowns: map[int]time.Duration{
			401: DefaultRefusedCooldown,
			429: DefaultRateLimitCooldown,
		},
		failure: DefaultFailureCooldown,
	}}
	for _, o := range opts {
		if o != nil {
			o(&p.config)
		}
	}
	if p.config.strategy > LeastRecentlyUsed {
		return nil, fmt.Errorf("%w: unknown pool strategy", ErrInvalidOption)
	}
	for status, d := range p.config.cooldowns {
		if status < 400 || status > 599 || d < 0 {
			return nil, fmt.Errorf("%w: a cooldown needs a status from 400 to 599 and no negative duration", ErrInvalidOption)
		}
	}
	if p.config.failure < 0 {
		return nil, fmt.Errorf("%w: the failure cooldown is negative", ErrInvalidOption)
	}
	if len(members) == 0 {
		return nil, fmt.Errorf("%w: a pool without members", ErrInvalidBinding)
	}
	seen := map[string]bool{}
	for i, m := range members {
		invalid := func(why string) error {
			// The name is not quoted: a secret may have been put there.
			return fmt.Errorf("%w: pool member %d: %s", ErrInvalidBinding, i, why)
		}
		switch {
		case m.Name == "" || len(m.Name) > maxName:
			return nil, invalid("no name, or one that is too long")
		case m.Provider == nil:
			return nil, invalid("no provider")
		case seen[m.Name]:
			return nil, invalid("the name is used twice")
		}
		seen[m.Name] = true
		p.members = append(p.members, &member{name: m.Name, entry: &entry{provider: m.Provider}})
	}
	return p, nil
}

// MemberStats is the state of one member of a [Pool]. It holds no secret.
type MemberStats struct {
	Name string
	// Chosen counts the requests that picked the member, whether or not they
	// were then sent.
	Chosen uint64
	// Cooled counts the upstream answers that cooled it down.
	Cooled uint64
	// Failed counts the times its provider gave no usable material.
	Failed uint64
	// CoolingUntil is when it can serve again, by the clock of the broker; zero
	// or past when it can serve now.
	CoolingUntil time.Time
}

// Stats returns the state of every member, in the order of the list.
func (p *Pool) Stats() []MemberStats {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]MemberStats, len(p.members))
	for i, m := range p.members {
		out[i] = MemberStats{Name: m.name, Chosen: m.chosen, Cooled: m.cooled, Failed: m.failed, CoolingUntil: m.until}
	}
	return out
}

// Format implements [fmt.Formatter] so that printing a Pool shows nothing of
// its members.
func (p *Pool) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "credential.Pool") }

// names returns the names of the members.
func (p *Pool) names() []string {
	out := make([]string, len(p.members))
	for i, m := range p.members {
		out[i] = m.name
	}
	return out
}

// claim ties the pool to a tenant and a host list, and reports whether they
// are the ones it is tied to.
func (p *Pool) claim(tenant string, hosts []string) bool {
	hosts = slices.Clone(hosts)
	slices.Sort(hosts)
	// A valid host holds no space.
	want := poolOwner{tenant, strings.Join(slices.Compact(hosts), " ")}
	p.owner.CompareAndSwap(nil, &want)
	return *p.owner.Load() == want
}

// choose picks a member that is not cooling down and not tried yet, and marks
// it as used.
func (p *Pool) choose(now time.Time, tried []bool) (int, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()
	first := 0
	if p.config.strategy == RoundRobin {
		first = p.next
	}
	found := -1
	for k := range p.members {
		i := (first + k) % len(p.members)
		m := p.members[i]
		if tried[i] || m.until.After(now) {
			continue
		}
		if found < 0 || p.config.strategy == LeastRecentlyUsed && m.used < p.members[found].used {
			found = i
		}
		if p.config.strategy != LeastRecentlyUsed {
			break
		}
	}
	if found < 0 {
		return 0, false
	}
	p.seq++
	p.members[found].used = p.seq
	p.members[found].chosen++
	p.next = (found + 1) % len(p.members)
	return found, true
}

// rest keeps m out until now+d, unless it already rests longer. The caller
// holds p.mu.
func (m *member) rest(now time.Time, d time.Duration) {
	if until := now.Add(d); d > 0 && until.After(m.until) {
		m.until = until
	}
}

func (p *Pool) fail(m *member, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	m.failed++
	m.rest(now, p.config.failure)
}

// report cools m down for an upstream status and returns for how long. A 401
// for a version that a newer one has replaced says nothing about the member.
func (p *Pool) report(m *member, status int, version string, now time.Time) time.Duration {
	d := p.config.cooldowns[status]
	if d <= 0 || status == 401 && !m.entry.isCurrent(version) {
		return 0
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	m.cooled++
	m.rest(now, d)
	return d
}

// fromPool returns material of one member of p. A member whose provider fails
// is passed over: nothing has been sent yet.
func (b *Broker) fromPool(ctx context.Context, p *Pool, ref string) (*member, Material, error) {
	tried := make([]bool, len(p.members))
	// ErrUnavailable is a cause, so that errors.Is finds it too.
	causes := []error{ErrUnavailable}
	for {
		if err := ctx.Err(); err != nil {
			return nil, Material{}, newError(ErrUnavailable, strconv.Quote(ref), err)
		}
		i, ok := p.choose(b.clock(), tried)
		if !ok {
			return nil, Material{}, newError(ErrPoolExhausted, strconv.Quote(ref), causes...)
		}
		tried[i] = true
		m := p.members[i]
		material, err := b.material(ctx, m.entry, ref)
		if err == nil {
			return m, material, nil
		}
		if ctx.Err() != nil {
			// The caller gave up, which says nothing about the member.
			return nil, Material{}, err
		}
		p.fail(m, b.clock())
		causes = append(causes, err)
	}
}
