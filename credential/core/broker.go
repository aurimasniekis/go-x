package credential

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/audit"
)

// The audit actions of the broker.
const (
	actionUse     = "credential.use"
	actionReplace = "credential.bindings.replace"
)

const (
	// maxName bounds a binding's tenant and reference, and the tenant in an
	// audit event.
	maxName = 256
	// maxMethod bounds the request method, which goes into audit events.
	maxMethod = 32
	// maxListed keeps the bindings listed in a replace event, with its other
	// details, within the recorder's default limit.
	maxListed = audit.DefaultMaxDetailsBytes - 256
)

// Broker attaches the credentials of a set of bindings to requests. Create it
// with [New]; the zero Broker has no bindings and refuses everything. It is
// safe for concurrent use and must not be copied after first use.
type Broker struct {
	config
	table   atomic.Pointer[map[key]*entry]
	lost    atomic.Uint64
	replace sync.Mutex // orders the records of Replace like its swaps
}

// AuditLost returns how many audit records the recorder of [WithAudit] has
// failed to write, whether or not the failure refused a request.
func (b *Broker) AuditLost() uint64 { return b.lost.Load() }

// record writes an event and reports a failure, which it counts.
func (b *Broker) record(ctx context.Context, e audit.Event) error {
	if b.audit == nil {
		return nil
	}
	err := b.audit.Record(ctx, e)
	if err != nil {
		b.lost.Add(1)
	}
	return err
}

type key struct{ tenant, ref string }

// entry is one binding of one table. A member of a pool has one of its own,
// with only the provider and its refresh state.
type entry struct {
	hosts    hostSet
	scheme   Scheme
	provider Provider // nil with a pool
	pool     *Pool

	mu      sync.Mutex
	flight  *flight
	current string // the Version the provider returned last
	refused string // the Version an upstream refused, until a newer one arrives
}

// New returns a Broker for bindings, which are copied. It returns an error
// wrapping [ErrInvalidBinding] for a binding without a reference, hosts,
// scheme or provider (or pool), with both a provider and a pool, with a pool
// that has no members or is bound to another tenant or host list, with a host that is not acceptable, or for two bindings
// with the same tenant and reference; and one wrapping [ErrInvalidOption] for
// an invalid option.
func New(bindings []Binding, opts ...Option) (*Broker, error) {
	b := &Broker{timeout: DefaultTimeout}
	for _, o := range opts {
		if o != nil {
			o(&b.config)
		}
	}
	if b.timeout <= 0 {
		return nil, fmt.Errorf("%w: timeout must be positive", ErrInvalidOption)
	}
	for _, h := range b.headers {
		if !validHeaderName(h) {
			return nil, fmt.Errorf("%w: a credential header name is not a header token", ErrInvalidOption)
		}
	}
	table, err := b.compile(bindings)
	if err != nil {
		return nil, err
	}
	if i := bindPools(bindings, true); i >= 0 {
		return nil, errPoolBound(bindings, i)
	}
	b.table.Store(&table)
	return b, nil
}

// Replace swaps all bindings at once. Every call of [Broker.Attach] uses
// either the old set or the new one, never a mix; a call that has already
// looked up its binding finishes with it.
//
// Refresh state starts anew. A provider kept across a Replace can be called by
// an old and a new binding at the same time, and a 401 for a request attached
// before the Replace is not passed on to the new binding ([Broker.Transport]
// does pass it on).
//
// With [WithAudit], a "credential.bindings.replace" event with the references,
// tenants and hosts of the new set is recorded before the swap; bindings that
// do not fit [audit.DefaultMaxDetailsBytes] are counted as "omitted". If it
// cannot be recorded, Replace returns an error wrapping [ErrAudit] and the
// sink's error, unless [WithBestEffortAudit] is set. ctx is only for that
// record, which takes its actor from it; canceling ctx does not stop the
// record. [New] records nothing about the first set: the caller has no request
// to attribute it to yet.
//
// Calls of Replace run one at a time, so that their records are in the order
// of their swaps: a call waits for the record of an earlier one whatever ctx
// says. The audit sink must not call Replace, which would deadlock.
//
// An invalid binding is an error as for [New]. On any error the old set stays,
// and no [Pool] of the new set is tied to its tenant and hosts. A pool that
// another broker ties while the record is written makes Replace fail after it;
// it then records the same event again with the outcome "failure" and the
// reason "pool_bound".
func (b *Broker) Replace(ctx context.Context, bindings []Binding) error {
	table, err := b.compile(bindings)
	if err != nil {
		return err
	}
	b.replace.Lock()
	defer b.replace.Unlock()
	if err := b.record(ctx, replaceEvent(bindings)); err != nil && !b.bestEffort {
		return newError(ErrAudit, "bindings not replaced", err)
	}
	// Pools are tied only now, so that a set that is not used ties none. Another
	// broker may have tied one while the record was written.
	if i := bindPools(bindings, true); i >= 0 {
		event := replaceEvent(bindings)
		event.Outcome, event.Reason = audit.OutcomeFailure, "pool_bound"
		_ = b.record(ctx, event) // a loss is counted
		return errPoolBound(bindings, i)
	}
	b.table.Store(&table)
	return nil
}

// replaceEvent describes a new set of bindings.
func replaceEvent(bindings []Binding) audit.Event {
	listed, size, omitted := []any{}, 0, 0
	for _, bd := range bindings {
		item := map[string]any{"ref": bd.Ref, "hosts": slices.Clone(bd.Hosts)}
		if bd.Tenant != "" {
			item["tenant"] = bd.Tenant
		}
		if bd.Pool != nil {
			item["members"] = bd.Pool.names()
		}
		// Strings, numbers and string slices always encode.
		data, _ := json.Marshal(item)
		if size+len(data)+1 > maxListed && bd.Pool != nil {
			// Long member names must not drop the binding from the record.
			delete(item, "members")
			item["members_omitted"] = len(bd.Pool.members)
			data, _ = json.Marshal(item)
		}
		if size+len(data)+1 > maxListed {
			omitted++
			continue
		}
		size += len(data) + 1
		listed = append(listed, item)
	}
	return audit.Event{
		Action: actionReplace, Outcome: audit.OutcomeSuccess,
		Target:  audit.Target{Kind: "credential_bindings"},
		Details: map[string]any{"bindings": listed, "count": len(bindings), "omitted": omitted},
	}
}

// compile checks bindings and copies them into a table.
func (b *Broker) compile(bindings []Binding) (map[key]*entry, error) {
	table := make(map[key]*entry, len(bindings))
	for i, bd := range bindings {
		invalid := func(why string) error {
			return fmt.Errorf("%w: binding %d (%q): %s", ErrInvalidBinding, i, bd.Ref, why)
		}
		if len(bd.Ref) > maxName || len(bd.Tenant) > maxName {
			// Not quoted: it is long.
			return nil, fmt.Errorf("%w: binding %d: the reference or tenant is too long", ErrInvalidBinding, i)
		}
		k := key{bd.Tenant, bd.Ref}
		switch {
		case bd.Ref == "":
			return nil, invalid("no reference")
		case len(bd.Hosts) == 0:
			return nil, invalid("no hosts")
		case bd.Scheme == nil:
			return nil, invalid("no scheme")
		case bd.Provider == nil && bd.Pool == nil:
			return nil, invalid("no provider")
		case bd.Provider != nil && bd.Pool != nil:
			return nil, invalid("both a provider and a pool")
		case bd.Pool != nil && len(bd.Pool.members) == 0:
			return nil, invalid("a pool without members")
		case table[k] != nil:
			return nil, invalid("duplicate tenant and reference")
		}
		e := &entry{scheme: bd.Scheme, provider: bd.Provider, pool: bd.Pool}
		for j, h := range bd.Hosts {
			// The value is not quoted: a URL pasted here may hold a password.
			if err := e.hosts.add(h, b.publicSuffix); err != nil {
				return nil, invalid("host " + strconv.Itoa(j) + ": " + err.Error())
			}
		}
		table[k] = e
	}
	if i := bindPools(bindings, false); i >= 0 {
		return nil, errPoolBound(bindings, i)
	}
	return table, nil
}

// errPoolBound refuses binding i, whose pool belongs to another.
func errPoolBound(bindings []Binding, i int) error {
	return fmt.Errorf("%w: binding %d (%q): the pool is bound to another tenant or host list",
		ErrInvalidBinding, i, bindings[i].Ref)
}

// Format implements [fmt.Formatter] so that printing a Broker shows nothing
// of its bindings or their material.
func (b *Broker) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "credential.Broker") }

func (b *Broker) lookup(tenant, ref string) *entry {
	if t := b.table.Load(); t != nil {
		return (*t)[key{tenant, ref}]
	}
	return nil
}

// Attach puts the credential that tenant knows as ref on out. It checks that
// out goes over https to a host of the binding, removes the credential headers
// already on it (see [WithCredentialHeaders]) and any URL user information,
// gets material from the provider and applies the scheme. out.URL is replaced
// by a copy, so another request that shares the URL is not changed.
//
// The caller sends out, without following redirects with it, and then calls
// done once with the upstream status, or 0 for no response; later calls do
// nothing. A 401 marks the material's version as refused, so that the next
// Attach asks the provider for a newer one. With a [Pool], done also cools the
// member down (see [WithCooldown]), so call it. out carries the secret after a
// successful Attach: do not log or keep it.
//
// ctx limits the wait for the provider, not the provider call itself. On an
// error, and on a panic of the scheme, the audit sink or the observer, out's
// headers, URL, Host and Method are as before; done is then nil. The error
// wraps [ErrUnknownRef], [ErrInvalidRequest] (also for a method that is not a
// token of at most 32 bytes), [ErrInsecure], [ErrHostNotBound],
// [ErrUnavailable] (with the provider's error or ctx's), [ErrPoolExhausted]
// (with ErrUnavailable and the providers' errors), [ErrScheme] (with the
// scheme's error) or [ErrAudit] (with the sink's error). Its message never
// includes the text of a provider's, scheme's or sink's error.
func (b *Broker) Attach(ctx context.Context, tenant, ref string, out *http.Request) (done func(status int), err error) {
	u, err := b.attach(ctx, tenant, ref, out)
	return u.done, err
}

// use is one successful attach.
type use struct {
	done     func(status int)
	entry    *entry
	material Material
	member   *member // of a pool, or nil
}

// attachOption changes how attach works.
type attachOption uint8

// unpooled makes attach return errPooled for a pool, before it chooses,
// records or observes anything: a request being sent again must not use one.
const unpooled attachOption = 1

var errPooled = errors.New("credential: the binding is a pool")

// attach is Attach that also returns what it used.
func (b *Broker) attach(ctx context.Context, tenant, ref string, out *http.Request, opts ...attachOption) (use, error) {
	obs := Observation{Tenant: tenant, Ref: ref}
	method := methodOf(out)
	a, err := b.apply(ctx, tenant, ref, out, slices.Contains(opts, unpooled), func(host, member string) error {
		event := b.event(tenant, ref, host, method, audit.OutcomeSuccess, "")
		addMember(&event, member)
		err := b.record(ctx, event)
		obs.AuditLost = err != nil
		if b.bestEffort {
			return nil
		}
		return err
	})
	if errors.Is(err, errPooled) {
		return use{}, err
	}
	attached := false
	if a.undo != nil {
		// The sink and the observer are the caller's code and may panic.
		defer func() {
			if !attached {
				a.undo()
			}
		}()
	}
	obs.Host, obs.Err, obs.PassedOver = a.host, err, a.passed
	if a.member != nil {
		obs.Member = a.member.name
	}
	if err != nil {
		// Only the broker's own kind: a cause may wrap any sentinel.
		kind := kindOf(err)
		if !errors.Is(kind, ErrAudit) {
			event := b.event(tenant, ref, a.host, method, outcomeOf(kind), reasonOf(kind))
			addMember(&event, obs.Member)
			lost := b.record(ctx, event) != nil
			obs.AuditLost = obs.AuditLost || lost
		}
	}
	if b.observer != nil {
		b.observer(ctx, obs)
	}
	if err != nil {
		return use{}, err
	}
	attached = true
	var once atomic.Bool
	ctx = context.WithoutCancel(ctx)
	e, host, version := a.entry, a.host, a.material.Version
	pool, used, name := e.pool, a.member, obs.Member
	done := func(status int) {
		if once.Swap(true) {
			return
		}
		seen := Observation{Done: true, Tenant: tenant, Ref: ref, Host: host, Status: status, Member: name}
		refresh := e
		if used != nil {
			refresh = used.entry
			seen.Cooldown = pool.report(used, status, version, b.clock())
		}
		if status == http.StatusUnauthorized {
			refresh.refuse(version)
			event := b.event(tenant, ref, host, method, audit.OutcomeFailure, "upstream_refused")
			addMember(&event, name)
			seen.AuditLost = b.record(ctx, event) != nil
		}
		if b.observer != nil {
			b.observer(ctx, seen)
		}
	}
	return use{done: done, entry: e, material: a.material, member: used}, nil
}

// refuseRedirect records and reports a redirect that will not be followed.
func (b *Broker) refuseRedirect(ctx context.Context, tenant, ref string, req *http.Request) error {
	var host string
	if req.URL != nil {
		// A request without a well-formed destination is recorded without one.
		host, _, _ = destination(req)
	}
	err := newError(ErrRedirect, "")
	event := b.event(tenant, ref, host, methodOf(req), audit.OutcomeDenied, "redirect")
	lost := b.record(ctx, event) != nil
	if b.observer != nil {
		b.observer(ctx, Observation{Tenant: tenant, Ref: ref, Host: host, Err: err, AuditLost: lost})
	}
	return err
}

// applied is what apply did to a request.
type applied struct {
	entry    *entry
	host     string // also set when apply fails after finding it
	material Material
	member   *member // of a pool; also set when apply fails after choosing it
	passed   int     // members passed over because their provider failed
	undo     func()  // takes the credential off again; set on success
}

// apply does the work of Attach. record runs after the scheme, so that a use
// that cannot be recorded is undone.
func (b *Broker) apply(ctx context.Context, tenant, ref string, out *http.Request, noPool bool,
	record func(host, member string) error,
) (a applied, err error) {
	if out == nil || out.URL == nil {
		return a, newError(ErrInvalidRequest, "no request or URL")
	}
	host, dest, err := destination(out)
	if err != nil {
		return a, err
	}
	a.host = host
	if !validMethod(out.Method) {
		return a, newError(ErrInvalidRequest, "the method is not a short token")
	}
	e := b.lookup(tenant, ref)
	if e == nil {
		return a, newError(ErrUnknownRef, strconv.Quote(ref))
	}
	if noPool && e.pool != nil {
		return a, errPooled
	}
	loopback := b.loopbackHTTP && out.URL.Scheme == "http" && isLoopback(host)
	if out.URL.Scheme != "https" && !loopback {
		return a, newError(ErrInsecure, strconv.Quote(ref))
	}
	if !e.hosts.match(host) {
		return a, newError(ErrHostNotBound, fmt.Sprintf("%q for %q", host, ref))
	}
	var m Material
	name := ""
	if e.pool != nil {
		if a.member, m, a.passed, err = b.fromPool(ctx, e.pool, ref); err == nil {
			name = a.member.name
		}
	} else {
		m, err = b.material(ctx, e, ref)
	}
	if err != nil {
		return a, err
	}

	// The scheme works on a copy of the URL, which another request may share.
	// restore puts back what the request had.
	before := *out
	restore := func() {
		out.Header, out.Trailer, out.Host = before.Header, before.Trailer, before.Host
		out.Method, out.URL = before.Method, before.URL
	}
	applying := false
	defer func() {
		if !applying {
			restore()
		}
	}()
	u := *before.URL
	u.User = nil
	out.URL = &u
	out.Header = b.strip(before.Header)
	if before.Trailer != nil {
		out.Trailer = b.strip(before.Trailer)
	}
	if err := e.scheme(out, m); err != nil {
		return a, newError(ErrScheme, strconv.Quote(ref), err)
	}
	if out.URL == nil {
		return a, newError(ErrInvalidRequest, "the scheme removed the URL")
	}
	if _, after, err := destination(out); err != nil || after != dest || out.URL.Scheme != before.URL.Scheme {
		return a, newError(ErrInvalidRequest, "the scheme changed the destination")
	}
	if err := record(host, name); err != nil {
		return a, newError(ErrAudit, strconv.Quote(ref), err)
	}
	applying = true
	a.entry, a.material, a.undo = e, m, restore
	return a, nil
}

// validMethod reports whether method is short enough for an audit event and a
// token. Empty means GET.
func validMethod(method string) bool {
	return method == "" || len(method) <= maxMethod && isToken(method)
}

// methodOf returns the method of out for an audit event, or "" when there is
// none that may be recorded.
func methodOf(out *http.Request) string {
	if out == nil || !validMethod(out.Method) {
		return ""
	}
	return out.Method
}

// destination returns the lowercase host out is sent to and that host with its
// port. It refuses a request whose URL and Host field could be read as two
// destinations.
func destination(out *http.Request) (host, dest string, err error) {
	bad := func(why string) (string, string, error) { return "", "", newError(ErrInvalidRequest, why) }
	u := out.URL
	if u.Opaque != "" {
		return bad("URL.Opaque is set")
	}
	if out.Method == http.MethodConnect {
		return bad("CONNECT")
	}
	host, dest, ok := splitDestination(u.Scheme, u.Host)
	if !ok {
		return bad("the URL has no well-formed host")
	}
	if out.Host != "" {
		if _, other, ok := splitDestination(u.Scheme, out.Host); !ok || other != dest {
			return bad("the Host field differs from the URL")
		}
	}
	return host, dest, nil
}

// splitDestination parses "host", "host:port", "[ipv6]" or "[ipv6]:port",
// refusing anything a URL parser could read differently.
func splitDestination(scheme, hostport string) (host, dest string, ok bool) {
	// Check before lowercasing: some non-ASCII letters lowercase to ASCII.
	for i := range len(hostport) {
		if hostport[i] <= 0x20 || hostport[i] >= 0x7f || hostport[i] == '%' {
			return "", "", false
		}
	}
	u := url.URL{Host: strings.ToLower(hostport)}
	host, port := u.Hostname(), u.Port()
	if !validHost(host) {
		return "", "", false
	}
	rebuilt := host
	if strings.Contains(host, ":") {
		rebuilt = "[" + host + "]"
	}
	if port != "" {
		if n, err := strconv.Atoi(port); err != nil || n < 1 || n > 65535 || strconv.Itoa(n) != port {
			return "", "", false
		}
		rebuilt += ":" + port
	}
	if rebuilt != u.Host {
		return "", "", false
	}
	if port == "" {
		port = "443"
		if scheme == "http" {
			port = "80"
		}
	}
	return host, host + " " + port, true
}

func isLoopback(host string) bool {
	if host == "localhost" {
		return true
	}
	a, err := netip.ParseAddr(host)
	return err == nil && a.IsLoopback()
}

// credentialHeaders are the headers a client could use to send a credential of
// its own. Host is listed because the transport ignores it.
func credentialHeaders() []string {
	return []string{
		"Authorization", "Proxy-Authorization", "Cookie", "Api-Key", "X-Api-Key",
		"X-Auth-Token", "X-Goog-Api-Key", "Private-Token", "Host",
	}
}

// strip returns a copy of h without credential headers and with canonical
// keys, so that a scheme's Set replaces every spelling of a header.
func (b *Broker) strip(h http.Header) http.Header {
	out := make(http.Header, len(h)+1)
	for name, values := range h {
		canonical := http.CanonicalHeaderKey(name)
		out[canonical] = append(out[canonical], values...)
	}
	for _, name := range credentialHeaders() {
		delete(out, name)
	}
	for _, name := range b.headers {
		delete(out, http.CanonicalHeaderKey(name))
	}
	return out
}

func (b *Broker) event(tenant, ref, host, method string, outcome audit.Outcome, reason string) audit.Event {
	details := map[string]any{}
	for k, v := range map[string]string{"tenant": cut(tenant, maxName), "host": host, "method": method} {
		if v != "" {
			details[k] = v
		}
	}
	return audit.Event{
		Action: actionUse, Outcome: outcome, Reason: reason,
		Target:  audit.Target{Kind: "credential", ID: ref},
		Details: details,
	}
}

// addMember names the pool member of a use in its event.
func addMember(e *audit.Event, member string) {
	if member != "" {
		e.Details["member"] = member
	}
}

// cut shortens s to at most n bytes without splitting a character.
func cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

// kindOf returns the sentinel of the broker's own error, not looking into its
// causes.
func kindOf(err error) error {
	if be, ok := errors.AsType[*brokerError](err); ok {
		return be.kind
	}
	return nil
}

// outcomeOf and reasonOf take a kind as kindOf returns it.
func outcomeOf(kind error) audit.Outcome {
	if errors.Is(kind, ErrUnavailable) || errors.Is(kind, ErrPoolExhausted) || errors.Is(kind, ErrScheme) {
		return audit.OutcomeFailure
	}
	return audit.OutcomeDenied
}

func reasonOf(kind error) string {
	switch {
	case errors.Is(kind, ErrUnknownRef):
		return "unknown_ref"
	case errors.Is(kind, ErrInsecure):
		return "insecure"
	case errors.Is(kind, ErrHostNotBound):
		return "host_not_bound"
	case errors.Is(kind, ErrUnavailable):
		return "unavailable"
	case errors.Is(kind, ErrPoolExhausted):
		return "pool_exhausted"
	case errors.Is(kind, ErrScheme):
		return "scheme_failed"
	default:
		return "invalid_request"
	}
}

func (c *config) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}
