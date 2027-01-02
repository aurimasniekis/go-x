package main

import (
	"context"
	"crypto/subtle"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/pki/ca"
)

// The fake services. Their names are reserved for examples.
const (
	hostAPI    = "api.example.com"
	hostEvents = "events.example.com"
	hostPinned = "pinned.example.com"
	hostStatus = "status.example.com"
	hostGit    = "git.example.com"
)

// upstream is every fake service in one server, and the name resolution that
// leads the gateway to it. In production these are other people's servers.
type upstream struct {
	// roots sign the fake services' certificates. The gateway trusts them for
	// upstream connections, and a tunneled client verifies them itself.
	roots []*x509.Certificate
	// aliases lets a test give a name to an address: string to netip.Addr.
	aliases sync.Map
}

var errNoSuchHost = errors.New("no such host")

// LookupNetIP implements gateway.Resolver.
func (u *upstream) LookupNetIP(_ context.Context, _, host string) ([]netip.Addr, error) {
	host = strings.TrimSuffix(host, ".")
	if a, ok := u.aliases.Load(host); ok {
		if ip, ok := a.(netip.Addr); ok {
			return []netip.Addr{ip}, nil
		}
	}
	switch host {
	case hostAPI, hostEvents, hostPinned, hostStatus, hostGit:
		return []netip.Addr{netip.IPv6Loopback()}, nil
	}
	return nil, errNoSuchHost
}

func (n *Node) openUpstream(ctx context.Context) error {
	// A certificate authority of the "other side", which has nothing to do
	// with the gateway's.
	theirs, err := ca.New(ca.NewMemory(), plainSealer{})
	if err != nil {
		return err
	}
	if _, err := theirs.Create(ctx, "upstreams", ca.Spec{}); err != nil {
		return err
	}
	certificate, err := theirs.Issue(ctx, ca.LeafRequest{
		Domain: "upstreams", DNSNames: []string{hostAPI, hostEvents, hostPinned, hostStatus, hostGit},
	})
	if err != nil {
		return err
	}
	roots, _, err := theirs.Roots(ctx, "upstreams")
	if err != nil {
		return err
	}
	n.upstream = &upstream{roots: roots}
	n.secret = newSecret("fake-api-secret-")
	server := &http.Server{
		Handler:           n.fakeServices(),
		ReadHeaderTimeout: 10 * time.Second,
		TLSConfig:         &tls.Config{MinVersion: tls.VersionTLS12, Certificates: []tls.Certificate{*certificate}},
		ErrorLog:          slog.NewLogLogger(slog.DiscardHandler, slog.LevelError),
	}
	n.onStop(func() { _ = server.Close() })
	for _, w := range n.workloads {
		listener := w.network.upstream
		n.running.Go(func() { n.serveFake(server, listener) })
	}
	return nil
}

func (n *Node) serveFake(s *http.Server, l net.Listener) {
	if err := s.ServeTLS(l, "", ""); err != nil && !errors.Is(err, http.ErrServerClosed) && !errors.Is(err, net.ErrClosed) {
		n.log.Error("fake upstream stopped", "error", err.Error())
	}
}

func (n *Node) fakeServices() http.Handler {
	files := repository()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		host, _, err := net.SplitHostPort(r.Host)
		if err != nil {
			host = r.Host
		}
		switch host {
		case hostAPI:
			// It does not echo the header: an upstream that does hands the
			// secret to the client.
			want := "Bearer " + n.secret.Reveal()
			if subtle.ConstantTimeCompare([]byte(r.Header.Get("Authorization")), []byte(want)) != 1 {
				http.Error(w, "credential missing or wrong", http.StatusUnauthorized)
				return
			}
			if r.Method == http.MethodPost {
				w.WriteHeader(http.StatusCreated)
				_, _ = io.WriteString(w, "item created (credential accepted)\n")
				return
			}
			_, _ = io.WriteString(w, "three items (credential accepted)\n")
		case hostEvents:
			stream(w, r)
		case hostPinned:
			_, _ = io.WriteString(w, "the pinned service\n")
		case hostStatus:
			// The lease token was for the gateway: it must not arrive here.
			if r.Header.Get("Authorization") != "" {
				http.Error(w, "got a credential that is not mine", http.StatusBadRequest)
				return
			}
			_, _ = io.WriteString(w, "all systems up\n")
		case hostGit:
			name, ok := strings.CutPrefix(r.URL.Path, repositoryPath)
			if !ok || !serveRepository(files, w, name) {
				http.NotFound(w, r)
			}
		default:
			http.NotFound(w, r)
		}
	})
}

// stream writes a line every second until the client or the gateway ends it.
func stream(w http.ResponseWriter, r *http.Request) {
	flusher := http.NewResponseController(w)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for i := 1; ; i++ {
		if _, err := fmt.Fprintf(w, "event %d\n", i); err != nil {
			return
		}
		if err := flusher.Flush(); err != nil {
			return
		}
		select {
		case <-r.Context().Done():
			return
		case <-tick.C:
		}
	}
}
