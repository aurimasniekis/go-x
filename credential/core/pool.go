package credential

import (
	"context"
	"crypto/rand"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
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

// lateRefusals is how many 401 answers for replaced versions, with no success
// between, cool a member down.
const lateRefusals = 2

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
// and later requests take others; the broker does not send the refused request
// again (the base transport may, see [Broker.Transport]). When
// no member can serve, [Broker.Attach] refuses with [ErrPoolExhausted]. See
// [Provider] for how a member's Version decides when a 401 cools it.
//
// A member has no tenant and no hosts: those are the binding's. A Pool belongs
// to the first tenant and host list it is bound with, and no other binding may
// use it with different ones.
//
// No rest lasts longer than the longest configured cooldown: one that seems to,
// because the clock has since stepped back, is cut to that when the pool is
// next used.
//
// Cooldowns and counts live in the Pool, so passing the same one to
// [Broker.Replace] keeps them and a new one starts without. They are in memory,
// of this process only. Create it with [NewPool]; the zero Pool has no members
// and cannot be bound. It is safe for concurrent use and must not be copied.
type Pool struct {
	config  poolConfig
	members []*member
	longest time.Duration // the longest configured cooldown

	// id orders the pools of a set, so that their bind locks cannot deadlock.
	id    string
	bind  sync.Mutex // guards owner
	owner *poolOwner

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
	late   uint64 // 401 answers for replaced versions since the last success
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
	p.id = rand.Text()
	p.longest = p.config.failure
	for _, d := range p.config.cooldowns {
		p.longest = max(p.longest, d)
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
	// Failed counts the choices that got no usable material from its provider.
	// Requests that waited for the same provider call each count.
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

// ownerOf is what a binding ties its pool to.
func ownerOf(bd Binding) poolOwner {
	hosts := slices.Clone(bd.Hosts)
	slices.Sort(hosts)
	// A valid host holds no space.
	return poolOwner{bd.Tenant, strings.Join(slices.Compact(hosts), " ")}
}

// bindPools returns the index of the first binding whose pool is tied to
// another tenant or host list, by an earlier broker or binding, or -1. With
// commit, and only when there is none, it ties every pool. All of that happens
// at once, also for brokers that bind the same pools at the same time.
func bindPools(bindings []Binding, commit bool) int {
	want := map[*Pool]poolOwner{}
	var pools []*Pool
	for i, bd := range bindings {
		if bd.Pool == nil {
			continue
		}
		owner := ownerOf(bd)
		other, ok := want[bd.Pool]
		if ok && other != owner {
			return i
		}
		if !ok {
			want[bd.Pool] = owner
			pools = append(pools, bd.Pool)
		}
	}
	slices.SortFunc(pools, func(a, b *Pool) int { return strings.Compare(a.id, b.id) })
	for _, p := range pools {
		p.bind.Lock()
	}
	defer func() {
		for _, p := range pools {
			p.bind.Unlock()
		}
	}()
	for i, bd := range bindings {
		if p := bd.Pool; p != nil && p.owner != nil && *p.owner != want[p] {
			return i
		}
	}
	if commit {
		for _, p := range pools {
			owner := want[p]
			p.owner = &owner
		}
	}
	return -1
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
		p.limit(m, now)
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

// limit cuts a rest that seems longer than any the pool gives, which happens
// when the clock has stepped back. The caller holds p.mu.
func (p *Pool) limit(m *member, now time.Time) {
	if latest := now.Add(p.longest); m.until.After(latest) {
		m.until = latest
	}
}

// rest keeps m out until now+d, unless it already rests longer. The caller
// holds p.mu.
func (p *Pool) rest(m *member, now time.Time, d time.Duration) {
	p.limit(m, now)
	if until := now.Add(d); d > 0 && until.After(m.until) {
		m.until = until
	}
}

func (p *Pool) fail(m *member, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	m.failed++
	p.rest(m, now, p.config.failure)
}

// report cools m down for an upstream status and returns for how long. One 401
// for a version that a newer one has replaced says nothing about the member,
// but lateRefusals of them with no success between do: a provider that returns
// a new version on every call would otherwise never cool down.
func (p *Pool) report(m *member, status int, version string, now time.Time) time.Duration {
	current := status != http.StatusUnauthorized || m.entry.isCurrent(version)
	p.mu.Lock()
	defer p.mu.Unlock()
	if status >= http.StatusOK && status < http.StatusBadRequest {
		m.late = 0
	}
	d := p.config.cooldowns[status]
	if d <= 0 {
		return 0
	}
	if !current {
		if m.late++; m.late < lateRefusals {
			return 0
		}
	}
	if status == http.StatusUnauthorized {
		m.late = 0
	}
	m.cooled++
	p.rest(m, now, d)
	return d
}

// fromPool returns material of one member of p. A member whose provider fails
// is passed over and counted: nothing has been sent yet.
func (b *Broker) fromPool(ctx context.Context, p *Pool, ref string) (*member, Material, int, error) {
	tried := make([]bool, len(p.members))
	// ErrUnavailable is a cause, so that errors.Is finds it too.
	causes := []error{ErrUnavailable}
	passed := 0
	for {
		if err := ctx.Err(); err != nil {
			return nil, Material{}, passed, newError(ErrUnavailable, strconv.Quote(ref), err)
		}
		i, ok := p.choose(b.clock(), tried)
		if !ok {
			return nil, Material{}, passed, newError(ErrPoolExhausted, strconv.Quote(ref), causes...)
		}
		tried[i] = true
		m := p.members[i]
		material, err := b.material(ctx, m.entry, ref)
		if err == nil {
			return m, material, passed, nil
		}
		if ctx.Err() != nil {
			// The caller gave up, which says nothing about the member.
			return nil, Material{}, passed, err
		}
		passed++
		p.fail(m, b.clock())
		causes = append(causes, err)
	}
}
