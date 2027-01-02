package main

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/auth/token"
	"github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/network/relay"
	"github.com/aurimasniekis/go-x/workload/identity"
)

var errUnknownWorkload = errors.New("unknown workload")

// workload is one client of the gateway: a job of a tenant.
type workload struct {
	name, tenant string
	// token is its lease token, for the proxy. It is the workload's own
	// secret: it goes into the workload's file and nowhere else.
	token string
	lease identity.Lease
	// The workload's transparent access; see networks.go.
	network network
}

// id is the identity the gateway and the rules see.
func (w *workload) id() string { return identityString(w.tenant, w.name) }

// identityString is the one form of a workload's identity. It carries the
// tenant, because a workload ID is unique only within one. Both parts are
// escaped: either may hold a "/", and workload "b/c" of tenant "a" must not be
// the workload "c" of tenant "a/b".
func identityString(tenant, workloadID string) string {
	return url.QueryEscape(tenant) + "/" + url.QueryEscape(workloadID)
}

// leaseString is the identity of a lease that access.Grant made: one start of
// a workload. With the lease in it, cutting one start leaves a newer one alone,
// and the audit log says which start it was.
func leaseString(tenant, workloadID, leaseID string) string {
	return identityString(tenant, workloadID) + "@" + url.QueryEscape(leaseID)
}

// gatewayID is the one form of a lease's identity, whichever way a connection
// comes in: Gateway.Disconnect cuts only the exact string. A lease that Grant
// made has the generation attribute.
func gatewayID(l identity.Lease) string {
	if l.Claims.Attributes["generation"] != "" {
		return leaseString(l.Claims.Tenant, l.Claims.WorkloadID, l.ID)
	}
	return identityString(l.Claims.Tenant, l.Claims.WorkloadID)
}

// openIdentities enrolls the demo workloads. A real application creates the
// enrollment where it starts a workload, and the workload enrolls itself with
// the single-use token; here one program does both.
func (n *Node) openIdentities(ctx context.Context) error {
	store := token.NewMemoryStore[identity.Claims]()
	var err error
	n.identities, err = identity.New(store, store,
		identity.WithAudit(n.audit.recorder),
		// Long, because nothing renews the leases here. A workload renews.
		identity.WithLeaseTTL(24*time.Hour),
		// Revoking ends what is open, not only what comes next: under both
		// forms of the identity (see gatewayID). When the store fails,
		// r.LeaseIDs may lack leases.
		identity.WithOnRevoke(func(_ context.Context, r identity.Revocation) {
			if n.gateway == nil {
				return
			}
			n.gateway.Disconnect(identityString(r.Tenant, r.WorkloadID))
			for _, id := range r.LeaseIDs {
				n.gateway.Disconnect(leaseString(r.Tenant, r.WorkloadID, id))
			}
		}),
	)
	if err != nil {
		return err
	}
	for _, w := range []*workload{{name: "build-agent", tenant: "acme"}, {name: "report-agent", tenant: "globex"}} {
		enrollment, _, err := n.identities.CreateEnrollment(ctx, identity.EnrollmentInput{
			Claims: identity.Claims{WorkloadID: w.name, Tenant: w.tenant},
		})
		if err != nil {
			return fmt.Errorf("enrollment of %s: %w", w.name, err)
		}
		loopback := netip.AddrFrom4([4]byte{127, 0, 0, 1})
		if w.token, w.lease, err = n.identities.Enroll(ctx, enrollment, loopback); err != nil {
			return fmt.Errorf("enroll %s: %w", w.name, err)
		}
		n.workloads = append(n.workloads, w)
	}
	return nil
}

// identityOf is the gateway identity of a lease. Nothing in it comes from the
// client.
func identityOf(l identity.Lease) gateway.Identity {
	return gateway.Identity{
		ID:         gatewayID(l),
		Tenant:     l.Claims.Tenant,
		Attributes: l.Claims.Attributes,
		ExpiresAt:  l.ExpiresAt,
	}
}

// identity returns the identity of a known workload.
func (n *Node) identity(id string) (gateway.Identity, bool) {
	for _, w := range n.workloads {
		if w.id() == id {
			return identityOf(w.lease), true
		}
	}
	return gateway.Identity{}, false
}

// authenticateProxy reads the lease token from the proxy credentials, which a
// client sends for HTTPS_PROXY=http://name:token@host. The name is ignored.
func (n *Node) authenticateProxy(ctx context.Context, r *http.Request) (gateway.Identity, error) {
	header := r.Header.Get("Proxy-Authorization")
	scheme, _, _ := strings.Cut(header, " ")
	basic := &http.Request{Header: http.Header{"Authorization": {header}}}
	_, lease, ok := basic.BasicAuth()
	if !ok || !strings.EqualFold(scheme, "Basic") {
		return gateway.Identity{}, errUnknownWorkload
	}
	from, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil {
		return gateway.Identity{}, errUnknownWorkload
	}
	l, err := n.identities.Authenticate(ctx, lease, from.Addr())
	if err != nil {
		return gateway.Identity{}, err
	}
	return identityOf(l), nil
}

// authenticateConn says who a transparent connection belongs to: each
// workload has its own listener, told apart by its port. That identity is only
// as good as the network that keeps others from the listener; on one machine,
// nothing does. network/relay carries a token with each connection instead.
func (n *Node) authenticateConn(ctx context.Context, c net.Conn) (gateway.Identity, error) {
	// A relayed connection says who it is with its token; see access.go.
	if _, relayed := c.(*relay.Conn); relayed {
		// Never by the address: that is what the token holder claims.
		if n.access == nil {
			return gateway.Identity{}, errUnknownWorkload
		}
		return n.access.identify(ctx, c)
	}
	return n.identityAt(ctx, c.LocalAddr())
}

// identityAt is the identity of the workload whose listener has this address,
// if its lease still works.
func (n *Node) identityAt(ctx context.Context, local net.Addr) (gateway.Identity, error) {
	ap, err := netip.ParseAddrPort(local.String())
	if err != nil {
		return gateway.Identity{}, errUnknownWorkload
	}
	for _, w := range n.workloads {
		if w.network.tlsPort != ap.Port() && w.network.dnsPort != ap.Port() {
			continue
		}
		l, err := n.identities.Validate(ctx, w.lease.ID)
		if err != nil {
			return gateway.Identity{}, err
		}
		return identityOf(l), nil
	}
	return gateway.Identity{}, errUnknownWorkload
}
