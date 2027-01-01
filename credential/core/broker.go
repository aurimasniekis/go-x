package credential

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aurimasniekis/go-x/audit"
)

// actionUse is the audit action of every event the broker records.
const actionUse = "credential.use"

// Broker attaches the credentials of a set of bindings to requests. Create it
// with [New]; the zero Broker has no bindings and refuses everything. It is
// safe for concurrent use and must not be copied after first use.
type Broker struct {
	config
	table atomic.Pointer[map[key]*entry]
	lost  atomic.Uint64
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

// entry is one binding of one table.
type entry struct {
	hosts    hostSet
	scheme   Scheme
	provider Provider

	mu      sync.Mutex
	flight  *flight
	current string // the Version the provider returned last
	refused string // the Version an upstream refused, until a newer one arrives
}

// New returns a Broker for bindings, which are copied. It returns an error
// wrapping [ErrInvalidBinding] for a binding without a reference, hosts,
// scheme or provider, with a host that is not acceptable, or for two bindings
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
	if err := b.Replace(bindings); err != nil {
		return nil, err
	}
	return b, nil
}

// Replace swaps all bindings at once. Every call of [Broker.Attach] uses
// either the old set or the new one, never a mix; a call that has already
// looked up its binding finishes with it. Refresh state starts anew, so a
// provider kept across a Replace can be called by an old and a new binding at
// the same time. On an error, which is as for [New], the old set stays.
func (b *Broker) Replace(bindings []Binding) error {
	table := make(map[key]*entry, len(bindings))
	for i, bd := range bindings {
		invalid := func(why string) error {
			return fmt.Errorf("%w: binding %d (%q): %s", ErrInvalidBinding, i, bd.Ref, why)
		}
		k := key{bd.Tenant, bd.Ref}
		switch {
		case bd.Ref == "":
			return invalid("no reference")
		case len(bd.Hosts) == 0:
			return invalid("no hosts")
		case bd.Scheme == nil:
			return invalid("no scheme")
		case bd.Provider == nil:
			return invalid("no provider")
		case table[k] != nil:
			return invalid("duplicate tenant and reference")
		}
		e := &entry{scheme: bd.Scheme, provider: bd.Provider}
		for j, h := range bd.Hosts {
			// The value is not quoted: a URL pasted here may hold a password.
			if err := e.hosts.add(h, b.publicSuffix); err != nil {
				return invalid("host " + strconv.Itoa(j) + ": " + err.Error())
			}
		}
		table[k] = e
	}
	b.table.Store(&table)
	return nil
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
// gets material from the provider and applies the scheme.
//
// The caller sends out, without following redirects with it, and then calls
// done once with the upstream status, or 0 for no response; later calls do
// nothing. A 401 marks the material's version as refused, so that the next
// Attach asks the provider for a newer one. out carries the secret after a
// successful Attach: do not log or keep it.
//
// ctx limits the wait for the provider, not the provider call itself. On an
// error out's headers, URL, Host and Method are as before and done is nil. The error wraps
// [ErrUnknownRef], [ErrInvalidRequest], [ErrInsecure], [ErrHostNotBound],
// [ErrUnavailable] (with the provider's error), [ErrScheme] (with the scheme's
// error), [ErrAudit] (with the sink's error) or ctx's error. Its message never
// includes the text of a provider's, scheme's or sink's error.
func (b *Broker) Attach(ctx context.Context, tenant, ref string, out *http.Request) (done func(status int), err error) {
	done, _, err = b.attach(ctx, tenant, ref, out)
	return done, err
}

// attach is Attach that also returns the version of the material used.
func (b *Broker) attach(ctx context.Context, tenant, ref string, out *http.Request) (func(int), string, error) {
	obs := Observation{Tenant: tenant, Ref: ref}
	var method string
	if out != nil {
		method = out.Method
	}
	e, host, version, err := b.apply(ctx, tenant, ref, out, func(host string) error {
		err := b.record(ctx, b.event(tenant, ref, host, method, audit.OutcomeSuccess, ""))
		obs.AuditLost = err != nil
		if b.bestEffort {
			return nil
		}
		return err
	})
	obs.Host, obs.Err = host, err
	if err != nil && !errors.Is(err, ErrAudit) {
		lost := b.record(ctx, b.event(tenant, ref, host, method, outcomeOf(err), reasonOf(err))) != nil
		obs.AuditLost = obs.AuditLost || lost
	}
	if b.observer != nil {
		b.observer(ctx, obs)
	}
	if err != nil {
		return nil, "", err
	}
	var once atomic.Bool
	ctx = context.WithoutCancel(ctx)
	return func(status int) {
		if once.Swap(true) {
			return
		}
		seen := Observation{Done: true, Tenant: tenant, Ref: ref, Host: host, Status: status}
		if status == http.StatusUnauthorized {
			e.refuse(version)
			seen.AuditLost = b.record(ctx, b.event(tenant, ref, host, method, audit.OutcomeFailure, "upstream_refused")) != nil
		}
		if b.observer != nil {
			b.observer(ctx, seen)
		}
	}, version, nil
}

// apply does the work of Attach. record runs after the scheme, so that a use
// that cannot be recorded is undone.
func (b *Broker) apply(ctx context.Context, tenant, ref string, out *http.Request, record func(host string) error) (e *entry, host, version string, err error) {
	if out == nil || out.URL == nil {
		return nil, "", "", newError(ErrInvalidRequest, "no request or URL")
	}
	host, dest, err := destination(out)
	if err != nil {
		return nil, "", "", err
	}
	if e = b.lookup(tenant, ref); e == nil {
		return nil, host, "", newError(ErrUnknownRef, strconv.Quote(ref))
	}
	loopback := b.loopbackHTTP && out.URL.Scheme == "http" && isLoopback(host)
	if out.URL.Scheme != "https" && !loopback {
		return nil, host, "", newError(ErrInsecure, strconv.Quote(ref))
	}
	if !e.hosts.match(host) {
		return nil, host, "", newError(ErrHostNotBound, fmt.Sprintf("%q for %q", host, ref))
	}
	m, err := b.material(ctx, e, ref)
	if err != nil {
		return nil, host, "", err
	}

	// The scheme may change the request in place or swap its fields; restore
	// undoes both.
	before, u, original := *out, out.URL, *out.URL
	restore := func() {
		out.Header, out.Trailer, out.Host, out.Method = before.Header, before.Trailer, before.Host, before.Method
		*u = original
		out.URL = u
	}
	out.Header = b.strip(before.Header)
	if before.Trailer != nil {
		out.Trailer = b.strip(before.Trailer)
	}
	out.URL.User = nil
	if err := e.scheme(out, m); err != nil {
		restore()
		return nil, host, "", newError(ErrScheme, strconv.Quote(ref), err)
	}
	if out.URL == nil {
		restore()
		return nil, host, "", newError(ErrInvalidRequest, "the scheme removed the URL")
	}
	if _, after, err := destination(out); err != nil || after != dest || out.URL.Scheme != original.Scheme {
		restore()
		return nil, host, "", newError(ErrInvalidRequest, "the scheme changed the destination")
	}
	if err := record(host); err != nil {
		restore()
		return nil, host, "", newError(ErrAudit, strconv.Quote(ref), err)
	}
	return e, host, m.Version, nil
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
	for k, v := range map[string]string{"tenant": tenant, "host": host, "method": method} {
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

func outcomeOf(err error) audit.Outcome {
	if errors.Is(err, ErrUnavailable) || errors.Is(err, ErrScheme) {
		return audit.OutcomeFailure
	}
	return audit.OutcomeDenied
}

func reasonOf(err error) string {
	for _, r := range []struct {
		err    error
		reason string
	}{
		{ErrUnknownRef, "unknown_ref"},
		{ErrInvalidRequest, "invalid_request"},
		{ErrInsecure, "insecure"},
		{ErrHostNotBound, "host_not_bound"},
		{ErrUnavailable, "unavailable"},
		{ErrScheme, "scheme_failed"},
	} {
		if errors.Is(err, r.err) {
			return r.reason
		}
	}
	return "refused"
}

func (c *config) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}
