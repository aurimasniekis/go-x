package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/network/relay"
	"github.com/aurimasniekis/go-x/pki/ca"
	"github.com/aurimasniekis/go-x/pki/trust"
	workloads "github.com/aurimasniekis/go-x/workload/core"
	"github.com/aurimasniekis/go-x/workload/identity"
)

// This file is what connects workload/core to the application: who a container
// is, what it has to trust and how that ends. It follows the guide of
// workload/core, "Writing an Access".

var (
	errNotInspecting = errors.New("this gateway inspects every connection")
	// errNotGranted refuses a lease of the same store that was not made for a
	// container, such as one a proxy client holds.
	errNotGranted = errors.New("the lease was not made for a relay")
)

// policyEgress is the one policy name this Access knows: the rules of the
// access document apply to the workload.
const policyEgress = "egress-demo"

// access registers a container with the identity store and the certificate
// authority, and answers the gateway about it.
type access struct {
	identities *identity.Manager
	authority  *ca.Manager
	// disconnect cuts what the gateway has open for one identity:
	// gateway.Gateway.Disconnect.
	disconnect func(id string)
	policies   map[string]bool // the names that exist
	// ports are the ports besides 80 and 443 that the gateway serves for a
	// container.
	ports []uint16
	// granted, if set, is told the gateway identity of a new grant, for the
	// page.
	granted func(id string)
}

// Grant implements workloads.Access.
func (a *access) Grant(ctx context.Context, start workloads.Start) (workloads.Grant, error) {
	var none workloads.Grant
	s := start.Spec
	// Refuse what is not understood, before anything is granted.
	for _, name := range s.Policies {
		if !a.policies[name] {
			return none, fmt.Errorf("%w: %q", workloads.ErrUnknownPolicy, name)
		}
	}
	// This gateway inspects every connection but its own tunnel exceptions.
	if s.Gateway.TLS != workloads.TLSRequired {
		return none, errNotInspecting
	}
	// The tenant is the trust domain of its certificate authority.
	certificates, _, err := a.authority.Roots(ctx, s.Tenant)
	if err != nil {
		return none, fmt.Errorf("roots: %w", err)
	}
	roots, err := trust.New(certificates...)
	if err != nil {
		return none, fmt.Errorf("roots: %w", err)
	}

	// The grant confirms only the extra ports that the gateway serves; the
	// Runner refuses a start that asks for another.
	var ports []uint16
	for _, p := range s.Gateway.Ports {
		if slices.Contains(a.ports, p) {
			ports = append(ports, p)
		}
	}

	attributes := maps.Clone(s.Labels)
	if attributes == nil {
		attributes = map[string]string{}
	}
	attributes["image"] = s.Image
	attributes["policies"] = strings.Join(s.Policies, ",")
	attributes["generation"] = strconv.FormatInt(start.Generation, 10)
	// Everything that can fail comes before this: a Grant that fails must not
	// leave something granted.
	enrollment, _, err := a.identities.CreateEnrollment(ctx, identity.EnrollmentInput{
		Claims: identity.Claims{WorkloadID: s.ID, Tenant: s.Tenant, Attributes: attributes},
	})
	if err != nil {
		return none, fmt.Errorf("enrollment: %w", err)
	}
	// The relay presents its token for every connection, and an enrollment
	// token works once: enroll here, and hand out the lease.
	token, lease, err := a.identities.Enroll(ctx, enrollment, netip.Addr{})
	if err != nil {
		return none, fmt.Errorf("enroll: %w", err)
	}
	if a.granted != nil {
		a.granted(gatewayID(lease))
	}
	return workloads.Grant{
		Ports:   ports,
		Token:   token,
		Roots:   roots,
		Expires: lease.ExpiresAt,
		// No ProxyURL: the image gets no proxy settings.
		Renew: func(ctx context.Context) (string, time.Time, error) {
			// Checks and extends in one atomic step of the store, and keeps
			// the lease: never enroll again.
			renewed, err := a.identities.Renew(ctx, token, netip.Addr{})
			if err != nil {
				return "", time.Time{}, fmt.Errorf("renew: %w", err)
			}
			return token, renewed.ExpiresAt, nil
		},
		Revoke: func(ctx context.Context) error {
			// This lease, not every lease of the ID: a newer start of the
			// same workload keeps its own.
			return a.revoke(ctx, s.Tenant, lease.ID, gatewayID(lease))
		},
	}, nil
}

// revoke ends one lease, and then cuts what is open for it.
func (a *access) revoke(ctx context.Context, tenant, leaseID, id string) error {
	err := a.identities.RevokeLease(ctx, tenant, leaseID)
	// Also when the store failed.
	a.disconnect(id)
	// An expired lease that was purged is gone: that is revoked.
	if errors.Is(err, identity.ErrNotFound) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("revoke: %w", err)
	}
	return nil
}

// lease is the lease behind a token that a relay sent. The store holds other
// leases too; only those that Grant made are taken here.
func (a *access) lease(ctx context.Context, token string) (identity.Lease, error) {
	l, err := a.identities.Authenticate(ctx, token, netip.Addr{})
	if err != nil {
		return identity.Lease{}, fmt.Errorf("authenticate: %w", err)
	}
	if l.Claims.Attributes["generation"] == "" {
		return identity.Lease{}, errNotGranted
	}
	return l, nil
}

// authorize is the relay listener's answer to "may this stream in at all?". It
// is asked for every service, DNS included.
func (a *access) authorize(ctx context.Context, token string, _ relay.Service, _ netip.AddrPort) error {
	_, err := a.lease(ctx, token)
	return err
}

// identify is the gateway's answer to "whose connection is this?".
func (a *access) identify(ctx context.Context, c net.Conn) (gateway.Identity, error) {
	stream, ok := c.(*relay.Conn)
	if !ok {
		return gateway.Identity{}, errUnknownWorkload
	}
	return a.identity(ctx, stream.Token())
}

func (a *access) identity(ctx context.Context, token string) (gateway.Identity, error) {
	lease, err := a.lease(ctx, token)
	if err != nil {
		return gateway.Identity{}, err
	}
	return identityOf(lease), nil
}
