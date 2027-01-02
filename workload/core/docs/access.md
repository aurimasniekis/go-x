---
title: Writing an Access
weight: 10
summary: Connect a Runner to your identity store, CA and gateway, and the mistakes that cost a revocation or leak a token.
---

A [`Runner`](../grant.go) knows no gateway, policy engine or CA. Your
`Access` connects them: it is asked once for each start, and answers with a
`Grant`: a token for the platform's relay, the CA roots the workload has to
trust, the URL of an explicit proxy if there is one, and how to end it all.

This one uses [workload/identity](../../identity) for the token,
[pki/ca](../../../pki/ca) for the roots and [gateway/core](../../../gateway/core)
as the gateway:

```go
import (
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

func (a *Access) Grant(ctx context.Context, s workload.Spec) (_ workload.Grant, err error) {
  // Refuse what is not understood, before anything is granted.
  for _, name := range s.Policies {
    if !a.Policies[name] {
      return workload.Grant{}, fmt.Errorf("%w: %q", workload.ErrUnknownPolicy, name)
    }
  }
  if s.Gateway.TLS != workload.TLSRequired {
    return workload.Grant{}, errors.New("this gateway inspects every connection")
  }
  // The trust domain of the CA is the tenant, as the gateway asks for it.
  certificates, _, err := a.CA.Roots(ctx, s.Tenant)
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
  attributes["image"] = s.Image
  attributes["policies"] = strings.Join(s.Policies, ",")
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
      renewed, err := a.Identity.Renew(ctx, token, netip.Addr{})
      if err != nil {
        return "", time.Time{}, err
      }
      return token, renewed.ExpiresAt, nil
    },
    Revoke: func(ctx context.Context) error {
      // This lease, not every lease of the ID: a newer start of the same
      // workload keeps its own.
      err := a.Identity.RevokeLease(ctx, s.Tenant, lease.ID)
      // Cuts what is open, also when the store failed.
      a.Gateway.Disconnect(lease.ID)
      return err
    },
  }, nil
}
```

The names in `Policies` mean what your gateway's decider makes of them: here
they travel as an attribute of the lease, and the decider reads it from
`Operation.Identity.Attributes`.

## The gateway's side

The relay sends the token of the grant with every connection, so the same
lookup answers for transparent connections and for the proxy:

```go
type connKey struct{}

// identify is the gateway's answer to "whose connection is this?".
func (a *Access) identify(ctx context.Context, c net.Conn) (gateway.Identity, error) {
  stream, ok := c.(*relay.Conn)
  if !ok {
    return gateway.Identity{}, errors.New("not a relayed connection")
  }
  lease, err := a.Identity.Authenticate(ctx, stream.Token(), netip.Addr{})
  if err != nil {
    return gateway.Identity{}, err
  }
  return gateway.Identity{
    ID: lease.ID, Tenant: lease.Claims.Tenant,
    Attributes: lease.Claims.Attributes, ExpiresAt: lease.ExpiresAt,
  }, nil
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
  net.Listener // the TCP service of the relay listener
  conns        chan net.Conn
}

func (l byPort) Accept() (net.Conn, error) {
  c, ok := <-l.conns
  if !ok {
    return nil, net.ErrClosed
  }
  return c, nil
}

// split gives the connections of proxyPort to the proxy and the rest to the
// transparent entry. The port is the one the workload connected to.
func split(tcp net.Listener, proxyPort uint16) (proxy, transparent byPort) {
  proxy, transparent = byPort{tcp, make(chan net.Conn)}, byPort{tcp, make(chan net.Conn)}
  go func() {
    defer close(proxy.conns)
    defer close(transparent.conns)
    for {
      c, err := tcp.Accept()
      if err != nil {
        return
      }
      to := transparent.conns
      if a, err := netip.ParseAddrPort(c.LocalAddr().String()); err == nil && a.Port() == proxyPort {
        to = proxy.conns
      }
      to <- c // give both listeners a server
    }
  }()
  return proxy, transparent
}
```

```go
g, err := gateway.New(append(access.options(), gateway.WithDecider(decider), gateway.WithCertificates(access.CA))...)
if err != nil {
  return err
}
access.Gateway = g

proxy, transparent := split(relays.Service(relay.TCP), 3128)
go func() { errs <- proxyServer(g).Serve(proxy) }()
go func() { errs <- g.ServeTransparent(ctx, transparent, gateway.Transparent{}) }()
go func() { errs <- dnsServer.Serve(ctx, relays.Service(relay.DNS)) }()
go func() { errs <- relays.Serve(ctx) }()
```

The gateway must serve DNS even for workloads without it: the Docker platform
asks a query to learn that the relay was accepted. The
[transparent access guide](../../../gateway/core/docs/transparent.md) of the
gateway has the DNS server.

## Mistakes to avoid

- **Handing out the enrollment token.** It works once. The relay presents its
  token for every connection, so the first would pass and all others fail.
- **Revoking by workload ID.** `Revoke(tenant, workloadID)` ends every start of
  that ID, also a newer one that is running. Revoke the lease you made.
- **Ignoring a policy name.** A name you do not know is not "no restriction".
  Fail with `ErrUnknownPolicy`.
- **Ignoring `s.Gateway.TLS`.** The Runner cannot make a gateway inspect
  anything. If yours cannot do what is asked, fail.
- **Failing with something still granted.** When `Grant` returns an error, the
  Runner revokes only what came back with it. Do what can fail before you
  enroll, as above, or return the `Revoke` with the error. A `Grant` that
  panics returns nothing, so it has to clean up itself.
- **A `Revoke` that only stops new connections.** Cut the open ones too
  (`Gateway.Disconnect`), also when the store failed. It may be called again
  after a failure, so it has to be safe to repeat.
- **A `Renew` that brings a revoked grant back.** Renew the same lease; never
  enroll again.
- **Quoting the token** in an error. The Runner cuts the tokens it knows out
  of the messages it passes on, but it does not see what you log, and before
  `Grant` returns it knows none.
- **Putting a secret where the workload reads it**: in `ProxyURL` or in
  `Spec.Env`. Credentials for upstream services belong to the gateway
  ([`Verdict` with a credential](../../../gateway/core)).
- **Trusting the author of the job.** `Labels`, `Tenant`, `ID` and `Policies`
  are handed to your policies as facts. Your application fills them in; do not
  take them from whoever chose the image.
