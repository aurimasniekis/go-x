package dns

import (
	"container/list"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// Defaults of the options of [NewForwarder].
const (
	// DefaultCacheSize is the number of cached answers.
	DefaultCacheSize = 4096
	// DefaultMinTTL is the shortest time a positive answer is kept.
	DefaultMinTTL = 5 * time.Second
	// DefaultMaxTTL is the longest time a positive answer is kept.
	DefaultMaxTTL = time.Hour
	// DefaultNegativeTTL is the longest time a negative answer is kept.
	DefaultNegativeTTL = 30 * time.Second
	// DefaultAttemptTimeout is how long one resolver has for one attempt.
	DefaultAttemptTimeout = 2 * time.Second
	// DefaultLookupTimeout is how long one lookup may take over all attempts.
	DefaultLookupTimeout = 5 * time.Second
	// DefaultMaxLookups is the number of lookups that may be under way.
	DefaultMaxLookups = 256
)

const (
	// maxResolvers is the most resolvers a Forwarder takes.
	maxResolvers = 8
	// rounds is how often each resolver is tried.
	rounds = 2
)

// ForwarderOption configures a [Forwarder].
type ForwarderOption func(*Forwarder) error

// Forwarder looks names up at configured resolvers and keeps the answers in a
// bounded cache. It is for the lookups of the program that holds it, such as a
// gateway looking up where to connect: see [Forwarder.LookupNetIP]. It is also a
// [Handler], which refuses every name unless [WithServedNames] says otherwise.
//
// It is safe for concurrent use and must be created with [NewForwarder]; the
// zero value has no resolver and fails with [ErrNoResolver]. It needs no
// closing: a lookup ends after the lookup timeout at the latest.
//
// A panic of the clock or of the random source of the message IDs during a
// lookup becomes an error of that lookup, which wraps [ErrUpstream]; later
// lookups are not affected.
type Forwarder struct {
	resolvers   []netip.AddrPort
	allow       func(ctx context.Context, q Query) (bool, error)
	now         func() time.Time
	size        int
	minTTL      time.Duration
	maxTTL      time.Duration
	negativeTTL time.Duration
	attempt     time.Duration
	timeout     time.Duration
	maxLookups  int

	randMu sync.Mutex
	rand   io.Reader

	mu      sync.Mutex
	entries map[question]*list.Element // of *entry
	recent  *list.List                 // most recently used first
	flights map[question]*flight
}

// question is what is asked and cached.
type question struct {
	name  string // normalized, without the trailing dot
	qtype dnsmessage.Type
}

// result is a positive or negative answer.
type result struct {
	kind  Kind
	addrs []netip.Addr
	ttl   time.Duration // 0: not to be cached
	at    time.Time     // when it was received
}

// left is how much of the TTL remains at now. Nothing remains after the clock
// went back to before the answer was received.
func (r result) left(now time.Time) time.Duration {
	age := now.Sub(r.at)
	if age < 0 || age >= r.ttl {
		return 0
	}

	return r.ttl - age
}

type entry struct {
	q   question
	res result
}

// flight is one lookup under way. res and err are set before done is closed.
type flight struct {
	done chan struct{}
	res  result
	err  error
}

// NewForwarder returns a Forwarder that asks resolvers, one to eight addresses
// with their ports, in the order given. The next one is asked when one does not
// give a usable answer; each is tried twice at most. The first time, an attempt
// gets no more than an equal part of the lookup timeout that is left for the
// resolvers not yet asked, so that each is asked before the time is up.
//
// The resolvers must be recursive, and the path to them trusted: the messages are
// neither encrypted nor signed. It returns [ErrNoResolver] for an empty list,
// and [ErrInvalidOption] for an unusable address or option value.
func NewForwarder(resolvers []netip.AddrPort, opts ...ForwarderOption) (*Forwarder, error) {
	if len(resolvers) == 0 {
		return nil, ErrNoResolver
	}

	if len(resolvers) > maxResolvers {
		return nil, fmt.Errorf("%w: %d resolvers, at most %d", ErrInvalidOption, len(resolvers), maxResolvers)
	}

	for _, r := range resolvers {
		if !r.IsValid() || r.Port() == 0 || r.Addr().Unmap().IsUnspecified() || r.Addr().IsMulticast() {
			return nil, fmt.Errorf("%w: resolver %v", ErrInvalidOption, r)
		}
	}

	f := &Forwarder{
		resolvers:   slices.Clone(resolvers),
		now:         time.Now,
		rand:        rand.Reader,
		size:        DefaultCacheSize,
		minTTL:      DefaultMinTTL,
		maxTTL:      DefaultMaxTTL,
		negativeTTL: DefaultNegativeTTL,
		attempt:     DefaultAttemptTimeout,
		timeout:     DefaultLookupTimeout,
		maxLookups:  DefaultMaxLookups,
		entries:     map[question]*list.Element{},
		recent:      list.New(),
		flights:     map[question]*flight{},
	}

	for _, opt := range opts {
		if err := opt(f); err != nil {
			return nil, err
		}
	}

	return f, nil
}

// WithServedNames lets [Forwarder.Resolve] look up the names allow accepts. It
// does not affect [Forwarder.LookupNetIP]. An error from allow becomes SERVFAIL.
// The default is nil: Resolve refuses every name and sends nothing.
//
// Whoever can ask a server that uses the Forwarder as its handler can have the
// accepted names looked up. That sends data to whoever answers for the name, so
// never give this to a server that untrusted clients can reach unless allow
// accepts only a fixed set of names.
func WithServedNames(allow func(ctx context.Context, q Query) (bool, error)) ForwarderOption {
	return func(f *Forwarder) error {
		f.allow = allow

		return nil
	}
}

// WithCacheSize limits the cache to n answers, one per name and record type; the
// least recently used one makes room. 0 turns the cache off. The default is
// [DefaultCacheSize].
func WithCacheSize(n int) ForwarderOption {
	return func(f *Forwarder) error {
		if n < 0 {
			return fmt.Errorf("%w: cache size %d", ErrInvalidOption, n)
		}

		f.size = n

		return nil
	}
}

// WithTTLBounds keeps a positive answer at least lowest and at most highest,
// whatever TTL the resolver gave. The default is [DefaultMinTTL] and
// [DefaultMaxTTL].
func WithTTLBounds(lowest, highest time.Duration) ForwarderOption {
	return func(f *Forwarder) error {
		if lowest < 0 || highest <= 0 || highest < lowest {
			return fmt.Errorf("%w: TTL bounds %v and %v", ErrInvalidOption, lowest, highest)
		}

		f.minTTL, f.maxTTL = lowest, highest

		return nil
	}
}

// WithNegativeTTL keeps a negative answer (no such name, or no address of the
// type) for at most d. The SOA record of the answer sets the time below that;
// an answer without one is not kept. 0 turns negative caching off. The default
// is [DefaultNegativeTTL].
func WithNegativeTTL(d time.Duration) ForwarderOption {
	return func(f *Forwarder) error {
		if d < 0 {
			return fmt.Errorf("%w: negative TTL %v", ErrInvalidOption, d)
		}

		f.negativeTTL = d

		return nil
	}
}

// WithAttemptTimeout gives one resolver at most d for one attempt, including the
// repeat over TCP of a truncated answer. The first attempt at each resolver is
// also limited to its part of the lookup timeout, see [NewForwarder]. The default
// is [DefaultAttemptTimeout].
func WithAttemptTimeout(d time.Duration) ForwarderOption {
	return func(f *Forwarder) error {
		if d <= 0 {
			return fmt.Errorf("%w: attempt timeout %v", ErrInvalidOption, d)
		}

		f.attempt = d

		return nil
	}
}

// WithLookupTimeout ends a lookup after d, over all attempts. The default is
// [DefaultLookupTimeout].
func WithLookupTimeout(d time.Duration) ForwarderOption {
	return func(f *Forwarder) error {
		if d <= 0 {
			return fmt.Errorf("%w: lookup timeout %v", ErrInvalidOption, d)
		}

		f.timeout = d

		return nil
	}
}

// WithMaxLookups limits the lookups under way, one per name and record type. A
// further one fails at once with [ErrBusy]. The default is [DefaultMaxLookups].
func WithMaxLookups(n int) ForwarderOption {
	return func(f *Forwarder) error {
		if n < 1 {
			return fmt.Errorf("%w: max lookups %d", ErrInvalidOption, n)
		}

		f.maxLookups = n

		return nil
	}
}

// WithForwarderClock sets the source of the current time for the age of cached
// answers. Timeouts always use the system clock. The default is [time.Now].
func WithForwarderClock(now func() time.Time) ForwarderOption {
	return func(f *Forwarder) error {
		if now == nil {
			return fmt.Errorf("%w: nil clock", ErrInvalidOption)
		}

		f.now = now

		return nil
	}
}

// WithRand sets the source of the message IDs. The default is [rand.Reader];
// anything that can be guessed makes answers easier to forge. Reads are not made
// at the same time.
func WithRand(r io.Reader) ForwarderOption {
	return func(f *Forwarder) error {
		if r == nil {
			return fmt.Errorf("%w: nil random source", ErrInvalidOption)
		}

		f.rand = r

		return nil
	}
}

// LookupNetIP returns the addresses of host, as [net.Resolver.LookupNetIP] does:
// network is "ip", "ip4" or "ip6", and with "ip" the IPv4 addresses come first.
// A trailing dot is optional and changes nothing: no search domain is ever
// added and no hosts file is read. A host that is an IP address is returned
// without a lookup.
//
// The addresses are what the resolver said, including private and loopback ones:
// check each address when connecting to it, not the name.
//
// With "ip", the addresses of one family are returned even if the lookup of the
// other failed. Every error is a [*net.DNSError] that wraps one of
// [ErrNotFound], [ErrUpstream], [ErrBusy], [ErrInvalidName], [ErrNoResolver] or
// the error of ctx; only another network gives a [net.UnknownNetworkError]. A
// lookup that timed out also matches [context.DeadlineExceeded]. When ctx ends,
// the lookup goes on for the other callers waiting for it and for the cache.
func (f *Forwarder) LookupNetIP(ctx context.Context, network, host string) ([]netip.Addr, error) {
	var types []dnsmessage.Type

	switch network {
	case "ip":
		types = []dnsmessage.Type{dnsmessage.TypeA, dnsmessage.TypeAAAA}
	case "ip4":
		types = []dnsmessage.Type{dnsmessage.TypeA}
	case "ip6":
		types = []dnsmessage.Type{dnsmessage.TypeAAAA}
	default:
		return nil, fmt.Errorf("dns: %w", net.UnknownNetworkError(network))
	}

	if addr, err := netip.ParseAddr(host); err == nil {
		if network != "ip" && addr.Unmap().Is4() != (network == "ip4") {
			return nil, lookupError(host, ErrNotFound)
		}

		return []netip.Addr{addr}, nil
	}

	name, err := lookupName(host)
	if err != nil {
		return nil, lookupError(host, err)
	}

	type answer struct {
		res result
		err error
	}

	answers := make([]answer, len(types))

	var wg sync.WaitGroup

	for i, t := range types {
		// Stays if the clock ends the goroutine, so that no answer is not
		// taken for "no such host".
		answers[i].err = errEnded()

		wg.Go(func() {
			answers[i].res, answers[i].err = f.lookup(ctx, question{name: name, qtype: t})
		})
	}

	wg.Wait()

	var (
		addrs  []netip.Addr
		failed error
	)

	for _, a := range answers {
		addrs = append(addrs, a.res.addrs...)
		failed = errors.Join(failed, a.err)
	}

	switch {
	case len(addrs) > 0:
		return addrs, nil
	case failed != nil:
		return nil, lookupError(host, failed)
	default:
		return nil, lookupError(host, ErrNotFound)
	}
}

// Resolve answers an A or AAAA question with what the resolvers say, for a name
// that [WithServedNames] accepts; every other type has no data and is not looked
// up. Without that option, and for a name it does not accept, the name does not
// exist and nothing is sent. The TTL is what remains of the cached answer.
//
// It returns an error, which a [Server] answers with SERVFAIL, if allow fails or
// the lookup does: errors wrap the same sentinels as those of
// [Forwarder.LookupNetIP].
func (f *Forwarder) Resolve(ctx context.Context, q Query) (Answer, error) {
	if f.allow == nil {
		// The zero Answer: no such name.
		return Answer{}, f.usable()
	}

	name, err := lookupName(q.Name)
	if err != nil {
		// Not a name that can exist. A [Server] never passes one on.
		return Answer{}, nil //nolint:nilerr // the zero Answer: no such name
	}

	q.Name = name

	ok, err := f.allow(ctx, q)
	if err != nil {
		return Answer{}, fmt.Errorf("dns: allow: %w", err)
	}

	if !ok {
		return Answer{}, nil
	}

	t := dnsmessage.Type(q.Type)
	if t != dnsmessage.TypeA && t != dnsmessage.TypeAAAA {
		return Answer{Kind: NoData}, nil
	}

	res, err := f.lookup(ctx, question{name: name, qtype: t})
	if err != nil {
		return Answer{}, err
	}

	ttl := res.left(f.now())
	if ttl <= 0 {
		ttl = -1 // sent as zero; 0 would mean DefaultTTL
	}

	return Answer{Kind: res.kind, Addrs: res.addrs, TTL: ttl}, nil
}

func (f *Forwarder) usable() error {
	if len(f.resolvers) == 0 {
		return ErrNoResolver
	}

	return nil
}

// lookupName normalizes a name to look up. Unlike the server, it takes
// single-label names.
func lookupName(host string) (string, error) {
	name, ok := normalizeName(strings.TrimSuffix(host, "."))
	if !ok || len(name) > maxNameLen {
		return "", ErrInvalidName
	}

	return name, nil
}

func lookupError(host string, err error) error {
	e := &net.DNSError{Err: err.Error(), Name: host, UnwrapErr: err}

	switch {
	case errors.Is(err, ErrNotFound):
		e.IsNotFound = true
	case errors.Is(err, context.DeadlineExceeded):
		e.IsTimeout, e.IsTemporary = true, true
	case errors.Is(err, ErrUpstream), errors.Is(err, ErrBusy):
		e.IsTemporary = true
	}

	return e
}

// lookup returns the cached answer to q, or waits for the one lookup of q under
// way, starting it if there is none. The addresses are the caller's.
func (f *Forwarder) lookup(ctx context.Context, q question) (res result, err error) {
	if err := f.usable(); err != nil {
		return result{}, err
	}

	// The clock is the caller's code, and this may be a goroutine of
	// LookupNetIP, where nothing else could recover.
	defer func() {
		if v := recover(); v != nil {
			res, err = result{}, panicError(v)
		}
	}()

	res, fl, err := f.join(ctx, q)
	if fl == nil {
		return res, err
	}

	select {
	case <-ctx.Done():
		return result{}, fmt.Errorf("dns: look up: %w", ctx.Err())
	case <-fl.done:
	}

	res = fl.res
	res.addrs = slices.Clone(res.addrs)

	return res, fl.err
}

// join returns the cached answer to q or the flight to wait for, which it
// starts if there is none.
func (f *Forwarder) join(ctx context.Context, q question) (result, *flight, error) {
	f.mu.Lock()
	defer f.mu.Unlock()

	if res, ok := f.cached(q); ok {
		return res, nil, nil
	}

	if fl := f.flights[q]; fl != nil {
		return result{}, fl, nil
	}

	if err := ctx.Err(); err != nil {
		return result{}, nil, fmt.Errorf("dns: look up: %w", err)
	}

	if len(f.flights) >= f.maxLookups {
		return result{}, nil, ErrBusy
	}

	fl := &flight{done: make(chan struct{})}
	f.flights[q] = fl

	// The lookup belongs to everyone who waits for it, so the end of one
	// caller's context does not end it.
	go f.fly(context.WithoutCancel(ctx), q, fl)

	return result{}, fl, nil
}

func panicError(v any) error { return fmt.Errorf("%w: panic: %v", ErrUpstream, v) }

// errEnded is the outcome of a lookup whose goroutine ended without one.
func errEnded() error { return fmt.Errorf("%w: goroutine ended", ErrUpstream) }

// cached returns the answer to q if it has not expired. f.mu is held.
func (f *Forwarder) cached(q question) (result, bool) {
	el, ok := f.entries[q]
	if !ok {
		return result{}, false
	}

	e, _ := el.Value.(*entry)
	if e.res.left(f.now()) <= 0 {
		f.recent.Remove(el)
		delete(f.entries, q)

		return result{}, false
	}

	f.recent.MoveToFront(el)

	res := e.res
	res.addrs = slices.Clone(res.addrs)

	return res, true
}

// store keeps res. f.mu is held and q is not cached: only its one flight stores.
func (f *Forwarder) store(q question, res result) {
	if f.size == 0 || res.ttl <= 0 {
		return
	}

	for f.recent.Len() >= f.size {
		oldest := f.recent.Back()
		e, _ := oldest.Value.(*entry)
		f.recent.Remove(oldest)
		delete(f.entries, e.q)
	}

	f.entries[q] = f.recent.PushFront(&entry{q: q, res: res})
}

// fly looks q up and gives the outcome to the cache and to those waiting.
func (f *Forwarder) fly(ctx context.Context, q question, fl *flight) {
	ctx, cancel := context.WithTimeout(ctx, f.timeout)
	defer cancel()

	// Deferred, so that those waiting are released whatever the clock or the
	// random source do.
	fl.err = errEnded()
	defer f.land(q, fl)

	defer func() {
		if v := recover(); v != nil {
			fl.res, fl.err = result{}, panicError(v)
		}
	}()

	fl.res, fl.err = f.ask(ctx, q)
}

// land ends the flight of q.
func (f *Forwarder) land(q question, fl *flight) {
	f.mu.Lock()
	defer f.mu.Unlock()
	defer close(fl.done)

	delete(f.flights, q)

	if fl.err == nil {
		f.store(q, fl.res)
	}
}

// ask asks the resolvers in turn until one gives a usable answer or the time is
// up. In the first round the time left is shared with the resolvers not yet
// asked, so that silent ones do not keep the later ones from being asked.
func (f *Forwarder) ask(ctx context.Context, q question) (result, error) {
	var last error

	for round := range rounds {
		for i, resolver := range f.resolvers {
			if err := ctx.Err(); err != nil {
				return result{}, fmt.Errorf("%w: %w", ErrUpstream, errors.Join(err, last))
			}

			limit := f.attempt
			if deadline, ok := ctx.Deadline(); ok && round == 0 {
				limit = min(limit, time.Until(deadline)/time.Duration(len(f.resolvers)-i))
			}

			res, err := f.exchange(ctx, limit, resolver, q)
			if err == nil {
				res.at = f.now()
				res.ttl = f.bound(res)

				return res, nil
			}

			last = err
		}
	}

	return result{}, fmt.Errorf("%w: %w", ErrUpstream, last)
}

// bound applies the TTL bounds to what the resolver said.
func (f *Forwarder) bound(res result) time.Duration {
	if res.kind == Addresses {
		return min(max(res.ttl, f.minTTL), f.maxTTL)
	}

	return min(res.ttl, f.negativeTTL)
}
