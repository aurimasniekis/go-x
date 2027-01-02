package main

import (
	"context"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/gateway/core"
)

// The one service endpoint: a base URL for a client that honors no proxy
// variable. A rule allows it by this name.
const endpointName = "status"

// serveEndpoints serves the endpoints on a listener of their own. The client
// presents its lease token as a bearer token, which does not go upstream. The
// listener is plain HTTP, which is only right on loopback.
func (n *Node) serveEndpoints(l net.Listener) error {
	// The fake upstream is on the ports of the transparent listeners.
	port := strconv.Itoa(int(n.workloads[0].network.tlsPort))
	handler, err := n.gateway.NewEndpointHandler(gateway.EndpointConfig{
		Endpoints: []gateway.Endpoint{{
			Name: endpointName, Upstream: "https://" + net.JoinHostPort(hostStatus, port), Plaintext: true,
		}},
		Authenticator:   gateway.AuthenticatorFunc(n.authenticateEndpoint),
		IdentityHeaders: []string{"Authorization"},
		Hosts:           []string{"127.0.0.1"},
	})
	if err != nil {
		return err
	}
	n.gateway.Serving(l.Addr())
	n.serveHTTP(&http.Server{Handler: handler, ReadHeaderTimeout: 10 * time.Second, IdleTimeout: time.Minute}, l)
	return nil
}

func (n *Node) authenticateEndpoint(ctx context.Context, r *http.Request) (gateway.Identity, error) {
	scheme, lease, _ := strings.Cut(r.Header.Get("Authorization"), " ")
	from, err := netip.ParseAddrPort(r.RemoteAddr)
	if err != nil || !strings.EqualFold(scheme, "Bearer") {
		return gateway.Identity{}, errUnknownWorkload
	}
	l, err := n.identities.Authenticate(ctx, lease, from.Addr())
	if err != nil {
		return gateway.Identity{}, err
	}
	return identityOf(l), nil
}
