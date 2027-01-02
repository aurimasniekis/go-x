---
title: Writing an Access
weight: 10
summary: Connect a Runner to your identity store, CA and gateway, and the mistakes that cost a revocation or leak a token.
---

A [`Runner`](../grant.go) knows no gateway, policy engine or CA. Your
`Access` connects them: it is asked once for each start, with a `Start` (the
`Spec` and the generation of this start), and answers with a `Grant`: a token for the platform's relay, the CA roots the workload has to
trust, the URL of an explicit proxy if there is one, and how to end it all.

This one uses [workload/identity](../../identity) for the token,
[pki/ca](../../../pki/ca) for the roots and [gateway/core](../../../gateway/core)
as the gateway. The module's tests run all of it as it is shown here, with the
released versions of the three, and with a stand-in for the DNS server and for
the relay beside the workload.

## Writing it

```go
import (

  "github.com/aurimasniekis/go-x/auth/token"
  gateway "github.com/aurimasniekis/go-x/gateway/core"
  "github.com/aurimasniekis/go-x/network/relay"
  "github.com/aurimasniekis/go-x/pki/ca"
  "github.com/aurimasniekis/go-x/pki/trust"
  workload "github.com/aurimasniekis/go-x/workload/core"
  "github.com/aurimasniekis/go-x/workload/identity"
)

// Access registers a workload with the identity store and the CA, and answers
// the gateway about it.
type Access struct {
  Identity *identity.Manager
  CA       *ca.Manager
  Gateway  *gateway.Gateway
  Policies map[string]bool // the names that exist
  ProxyURL string          // such as "http://proxy.gateway.internal:3128"
}

// newIdentities is the identity store. Whatever revokes a lease through it,
// also an administrator's page, cuts what the gateway has open for the lease.
func (a *Access) newIdentities(enrollments, leases token.Store[identity.Claims]) (*identity.Manager, error) {
  return identity.New(enrollments, leases, identity.WithOnRevoke(a.cut))
}

func (a *Access) cut(_ context.Context, r identity.Revocation) {
  for _, leaseID := range r.LeaseIDs {
    a.disconnect(r.Tenant, r.WorkloadID, leaseID)
  }
}

func (a *Access) disconnect(tenant, workloadID, leaseID string) {
  // A process that only cleans up after a crash may have no gateway.
  if a.Gateway != nil {
    a.Gateway.Disconnect(identityID(tenant, workloadID, leaseID))
  }
}

// identityID is the gateway identity of a lease: one for each lease, and
// readable in audit entries. It is the string form of identity.Name, which keeps
// two workloads from reading the same, and identity.ParseName reads it back.
func identityID(tenant, workloadID, leaseID string) string {
  return identity.Name{Tenant: tenant, WorkloadID: workloadID, LeaseID: leaseID}.String()
}

// purpose is the attribute that marks the leases Grant makes. Nothing else that
// writes to the same store may set it.
const purpose, purposeRelay = "purpose", "relay"

func (a *Access) Grant(ctx context.Context, start workload.Start) (_ workload.Grant, err error) {
  s := start.Spec
  // Refuse what is not understood, before anything is granted.
  for _, name := range s.Policies {
    if !a.Policies[name] {
      return workload.Grant{}, fmt.Errorf("%w: %q", workload.ErrUnknownPolicy, name)
    }
  }
  if s.Gateway.TLS != workload.TLSRequired {
    return workload.Grant{}, errors.New("this gateway inspects every connection")
  }
  // The trust domain of the CA is the tenant, and "default" for no tenant:
  // what pki/ca makes of it for the gateway unless told otherwise.
  domain := s.Tenant
  if domain == "" {
    domain = "default"
  }
  certificates, _, err := a.CA.Roots(ctx, domain)
  if err != nil {
    return workload.Grant{}, err
  }
  roots, err := trust.New(certificates...)
  if err != nil {
    return workload.Grant{}, err
  }

  attributes := maps.Clone(s.Labels)
  if attributes == nil {
    attributes = map[string]string{}
  }
  attributes[purpose] = purposeRelay // after the labels, which cannot set it
  attributes["image"] = s.Image
  attributes["policies"] = strings.Join(s.Policies, ",")
  attributes["generation"] = strconv.FormatInt(start.Generation, 10)
  enrollment, _, err := a.Identity.CreateEnrollment(ctx, identity.EnrollmentInput{
    Claims: identity.Claims{WorkloadID: s.ID, Tenant: s.Tenant, Attributes: attributes},
  })
  if err != nil {
    return workload.Grant{}, err
  }
  // The relay presents its token for every connection, and an enrollment
  // token works once: enroll here, and hand out the lease.
  token, lease, err := a.Identity.Enroll(ctx, enrollment, netip.Addr{})
  if err != nil {
    return workload.Grant{}, err
  }
  return workload.Grant{
    Token:    token,
    Roots:    roots,
    ProxyURL: a.ProxyURL,
    Expires:  lease.ExpiresAt,
    Renew: func(ctx context.Context) (string, time.Time, error) {
      // Checks and extends in one atomic step of the store.
      renewed, err := a.Identity.Renew(ctx, token, netip.Addr{})
      if err != nil {
        return "", time.Time{}, err
      }
      return token, renewed.ExpiresAt, nil
    },
    Revoke: func(ctx context.Context) error {
      // This lease, not every lease of the ID: a newer start of the
      // same workload keeps its own.
      return a.revoke(ctx, s.Tenant, s.ID, lease.ID)
    },
  }, nil
}

// revoke ends one lease.
func (a *Access) revoke(ctx context.Context, tenant, id, leaseID string) error {
  err := a.Identity.RevokeLease(ctx, tenant, leaseID)
  // The hook has cut what is open, unless the store could not look the
  // lease up: cut it all the same.
  a.disconnect(tenant, id, leaseID)
  // An expired lease that was purged is gone: that is revoked.
  if errors.Is(err, identity.ErrNotFound) {
    return nil
  }
  return err
}

// RevokeStart ends what one start of a workload was granted, for a process
// that no longer has its Grant.
func (a *Access) RevokeStart(ctx context.Context, tenant, id string, generation int64) error {
  leases, err := a.Identity.List(ctx, tenant, id)
  if err != nil {
    return err
  }
  for _, lease := range leases {
    if lease.Claims.Attributes["generation"] == strconv.FormatInt(generation, 10) {
      err = errors.Join(err, a.revoke(ctx, tenant, id, lease.ID))
    }
  }
  return err
}
```

The names in `Policies` mean what your gateway's decider makes of them: here
they travel as an attribute of the lease, and the decider reads it from
`Operation.Identity.Attributes`. `RevokeStart` is for
[leftovers of a crash](running.md).

The `Access` above confirms no extra gateway port, so a `Spec` with
`Gateway.Ports` is refused. To serve one, list it in `Grant.Ports`: only the
ports of `s.Gateway.Ports` that your gateway really serves. A workload without a
network never reaches the `Access`.

## The gateway's side

The relay sends the token of the grant with every stream, so one lookup,
`identity`, answers for every entry. The gateway identity it returns is what
`Disconnect` takes, so build it nowhere else. The authorizer would accept every
lease of the store: one that shares the store with other leases has to refuse
those that `Grant` did not make, here by their `purpose` attribute.

```go
type connKey struct{}

// identity is who holds a token. Every entry asks it.
func (a *Access) identity(ctx context.Context, token string) (gateway.Identity, error) {
  lease, err := a.Identity.Authenticate(ctx, token, netip.Addr{})
  if err != nil {
    return gateway.Identity{}, err
  }
  if lease.Claims.Attributes[purpose] != purposeRelay {
    return gateway.Identity{}, errors.New("not a lease for a relay")
  }
  return gateway.Identity{
    ID:     identityID(lease.Claims.Tenant, lease.Claims.WorkloadID, lease.ID),
    Tenant: lease.Claims.Tenant, Attributes: lease.Claims.Attributes, ExpiresAt: lease.ExpiresAt,
  }, nil
}

// authorize is the relay listener's answer to "may this stream in at all?".
// It is asked for every service, also DNS.
func (a *Access) authorize(ctx context.Context, token string, _ relay.Service, _ netip.AddrPort) error {
  _, err := a.identity(ctx, token)
  return err
}

// identify is the gateway's answer to "whose connection is this?".
func (a *Access) identify(ctx context.Context, c net.Conn) (gateway.Identity, error) {
  stream, ok := c.(*relay.Conn)
  if !ok {
    return gateway.Identity{}, errors.New("not a relayed connection")
  }
  return a.identity(ctx, stream.Token())
}

// options are what the gateway is built with, for transparent connections and
// for the explicit proxy.
func (a *Access) options() []gateway.Option {
  return []gateway.Option{
    gateway.WithConnAuthenticator(gateway.ConnAuthenticatorFunc(a.identify)),
    gateway.WithAuthenticator(gateway.AuthenticatorFunc(
      func(ctx context.Context, _ *http.Request) (gateway.Identity, error) {
        c, ok := ctx.Value(connKey{}).(net.Conn)
        if !ok {
          return gateway.Identity{}, errors.New("no connection")
        }
        return a.identify(ctx, c)
      })),
  }
}

// proxyServer serves the explicit proxy on the relayed connections of the
// proxy's port.
func proxyServer(g *gateway.Gateway) *http.Server {
  return &http.Server{
    Handler:           g,
    ReadHeaderTimeout: 10 * time.Second,
    ConnContext: func(ctx context.Context, c net.Conn) context.Context {
      return context.WithValue(ctx, connKey{}, c)
    },
  }
}
```

One relay listener hands out every TCP connection of every workload. Give the
ones to the proxy's port to the proxy, and the rest to the transparent entry:

```go
// byPort is the listener of one server: the relayed connections of some ports.
type byPort struct {
  net.Listener // the TCP service of the relay listener, for its address
  conns        chan net.Conn
  closed       chan struct{}
  once         *sync.Once
}

func (l byPort) Accept() (net.Conn, error) {
  select {
  case c, ok := <-l.conns:
    if ok {
      return c, nil
    }
  case <-l.closed:
  }
  return nil, net.ErrClosed
}

// Close closes this half only.
func (l byPort) Close() error {
  l.once.Do(func() { close(l.closed) })
  return nil
}

// split gives the connections of proxyPort to the proxy and the rest to the
// transparent entry. The port is the one the workload connected to.
func split(tcp net.Listener, proxyPort uint16) (proxy, transparent byPort) {
  half := func() byPort { return byPort{tcp, make(chan net.Conn), make(chan struct{}), new(sync.Once)} }
  proxy, transparent = half(), half()
  go func() {
    defer close(proxy.conns)
    defer close(transparent.conns)
    for {
      c, err := tcp.Accept()
      if err != nil {
        return
      }
      to := transparent
      if a, err := netip.ParseAddrPort(c.LocalAddr().String()); err == nil && a.Port() == proxyPort {
        to = proxy
      }
      select {
      case to.conns <- c:
      case <-to.closed: // its server has stopped
        _ = c.Close()
      }
    }
  }()
  return proxy, transparent
}
```

Then put it together. `relay.WithAuthorizer` is what refuses a stream of a
revoked or made-up token before any server sees it. `dnsTokens` is for rules
about names that differ between workloads: a `dns.Query` of
[network/dns](../../../network/dns) does not lead to a token, so the handler of
the DNS server asks `access.identity(ctx, names.token(q.Remote))` for each
query. Give the relay listener one address, not a wildcard, so that no two open
streams come from the same one.

```go
// dnsService is a DNS server, such as the one of network/dns.
type dnsService interface {
  Serve(ctx context.Context, l net.Listener) error
}

// dnsTokens remembers the token of each open DNS stream, because a DNS query
// says only which address it came from.
type dnsTokens struct {
  net.Listener          // the DNS service of the relay listener
  open         sync.Map // netip.AddrPort of the other end to *dnsStream
}

type dnsStream struct {
  net.Conn
  token string
  from  netip.AddrPort
  in    *dnsTokens
}

func (d *dnsTokens) Accept() (net.Conn, error) {
  c, err := d.Listener.Accept()
  if err != nil {
    return nil, err
  }
  stream, relayed := c.(interface{ Token() string }) // a *relay.Conn
  if from, err := netip.ParseAddrPort(c.RemoteAddr().String()); err == nil && relayed {
    // Unmapped, as dns.Query.Remote is.
    s := &dnsStream{c, stream.Token(), netip.AddrPortFrom(from.Addr().Unmap(), from.Port()), d}
    d.open.Store(s.from, s)
    return s, nil
  }
  return c, nil // not remembered, so its queries have no token
}

// token is "", which no lease has, for an address that has no stream.
func (d *dnsTokens) token(from netip.AddrPort) string {
  v, _ := d.open.Load(from)
  if s, ok := v.(*dnsStream); ok {
    return s.token
  }
  return ""
}

func (s *dnsStream) Close() error {
  // Its own entry only: a newer stream may have the address by now.
  s.in.open.CompareAndDelete(s.from, s)
  return s.Conn.Close()
}

func serve(ctx context.Context, access *Access, tcpListener net.Listener, tlsConfig *tls.Config,
  decider gateway.Decider, dnsServer dnsService, names *dnsTokens, errs chan<- error,
) error {
  relays, err := relay.NewListener(tcpListener, tlsConfig, relay.WithAuthorizer(access.authorize))
  if err != nil {
    return err
  }
  g, err := gateway.New(append(access.options(), gateway.WithDecider(decider), gateway.WithCertificates(access.CA))...)
  if err != nil {
    return err
  }
  access.Gateway = g

  proxy, transparent := split(relays.Service(relay.TCP), 3128)
  go func() { errs <- proxyServer(g).Serve(proxy) }()
  go func() { errs <- g.ServeTransparent(ctx, transparent, gateway.Transparent{}) }()
  names.Listener = relays.Service(relay.DNS)
  go func() { errs <- dnsServer.Serve(ctx, names) }()
  go func() { errs <- relays.Serve(ctx) }()
  return nil
}
```

The gateway must serve DNS even for workloads without it: the Docker platform
asks a query to learn that the relay was accepted. The
[transparent access guide](../../../gateway/core/docs/transparent.md) of the
gateway has the DNS server.

`WithOnRevoke` reports the calls on that `Manager` only: a revocation by another
process cuts nothing here. A revocation that returned an error has to be
repeated.

Two things end later than you might expect:

- The authorizer is asked when a stream opens. A stream that is already open is
  not asked again: the gateway cuts its own connections on `Disconnect`, but a
  DNS stream of a revoked workload stays open. A handler that asks for the
  identity on each query, as above, refuses its queries.
- The gateway cuts an open connection at the lease expiry that it read when it
  authenticated it, although the lease has been renewed since. A transfer
  that takes longer than the lease lifetime (`identity.WithLeaseTTL`) is cut.

## Mistakes to avoid

- **Handing out the enrollment token.** It works once. The relay presents its
  token for every connection, so the first would pass and all others fail.
- **A relay listener without `WithAuthorizer`.** Every stream then reaches
  its server whatever its token, and a DNS server checks none: a revoked or
  made-up token still resolves names, which with a forwarding resolver is a way
  out.
- **Revoking by workload ID.** `Revoke(tenant, workloadID)` ends every start of
  that ID, also a newer one that is running. Revoke the lease you made, or the
  ones of that ID and generation.
- **Revoking past the gateway.** `identity.Revoke`, `RevokeLease` and a page
  that calls them end the lease and cut no open connection, unless
  `identity.WithOnRevoke` disconnects each of `Revocation.LeaseIDs`.
- **Two forms of gateway identity.** `Disconnect` takes the exact string: a
  connection that another entry named differently is not cut.
- **Accepting any lease** of a store that holds other kinds too.
- **Ignoring a policy name.** A name you do not know is not "no restriction".
  Fail with `ErrUnknownPolicy`.
- **Ignoring `s.Gateway.TLS`.** The Runner cannot make a gateway inspect
  anything. If yours cannot do what is asked, fail.
- **Failing with something still granted.** When `Grant` returns an error, the
  Runner revokes only what came back with it. Do what can fail before you
  enroll, as above, or return the `Revoke` with the error. A `Grant` that
  panics returns nothing, so it has to clean up itself.
- **A `Revoke` that only stops new connections.** Cut the open ones too, also
  when the store failed. It may be called again after a failure, so it has to
  be safe to repeat.
- **A `Revoke` that fails because there is nothing left.** A store that has
  purged an expired lease answers that it does not know it. That counts as
  revoked; passed on as an error, the Runner would repeat it until `Close`, and
  `Close` would report it every time.
- **A `Renew` that brings a revoked grant back.** It may run at the same time
  as `Revoke`, so check and extend in one atomic step, as `identity.Renew`
  does. Renew the same lease; never enroll again.
- **Quoting the token** in an error. The Runner cuts the tokens it knows out
  of the messages it passes on, but it does not see what you log, and before
  `Grant` returns it knows none.
- **Putting a secret where the workload reads it**: in `ProxyURL` or in
  `Spec.Env`. Credentials for upstream services belong to the gateway
  ([`Verdict` with a credential](../../../gateway/core)).
- **Trusting the author of the job.** `Labels`, `Tenant`, `ID` and `Policies`
  are handed to your policies as facts. Your application fills them in; do not
  take them from whoever chose the image.
