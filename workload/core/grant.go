package workload

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/aurimasniekis/go-x/pki/trust"
)

// Grant is what [Access] returns for one workload. Token, Roots and Revoke are
// required, and Ports when the Spec has extra gateway ports. Printing or logging a Grant leaves out the token and the proxy URL.
type Grant struct {
	// Token is what the platform's relay presents to the gateway for every
	// connection, so it has to work more than once: a lease, not a single-use
	// enrollment token. It is for the relay only, never for the workload.
	Token string
	// Roots are the public certificates of the CA that the gateway answers the
	// workload with.
	Roots trust.Bundle
	// ProxyURL is "" when there is no explicit proxy. It is http or https with
	// a host and an optional port, and no user, password or path: the workload
	// can read it.
	ProxyURL string
	// Ports are the ports of Spec.Gateway.Ports that the gateway serves for
	// this workload. One that is missing here is [ErrInvalidGrant], so an
	// Access that does not know extra ports is refused rather than obeyed.
	// A port that the Spec does not name is ignored, never opened.
	Ports []uint16
	// Revoke ends the grant, and every token that Renew returned for it. It is
	// required. The Runner calls it one at a time, but again after it failed,
	// also while an earlier call that ignored its context still runs, and again
	// after it succeeded when a Renew returned since, so it has to be safe to
	// repeat. The Runner gives up waiting for a call after a while (see
	// [WithRevokeTimeout]).
	Revoke func(ctx context.Context) error

	// Expires is when Token stops working. The zero time means that it does not
	// expire by itself: then only Revoke ends it.
	Expires time.Time
	// Renew returns the token to use from now on, which may be the same, and
	// when it stops working. The platform calls it before Expires, from another
	// goroutine, and its context is canceled when the grant is to be revoked.
	// It may overlap with Revoke all the same: it must check that the grant is
	// not revoked in the same atomic step that issues or extends the token, and
	// fail once it was. nil: the token is not renewed, and the workload loses
	// access at Expires; a Grant that has expired already is then
	// [ErrInvalidGrant].
	Renew func(ctx context.Context) (token string, expires time.Time, err error)
}

// Format implements [fmt.Formatter] without the token or the proxy URL.
func (g Grant) Format(f fmt.State, _ rune) {
	_, _ = fmt.Fprintf(f, "workload.Grant{Token:%s Roots:%d Expires:%s}", redacted, g.Roots.Len(),
		g.Expires.Format(time.RFC3339))
}

// LogValue implements [slog.LogValuer] without the token or the proxy URL.
func (g Grant) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("token", redacted), slog.Int("roots", g.Roots.Len()), slog.Time("expires", g.Expires),
	)
}

// Start is one start of a workload, as [Access] is asked to grant it. Printing
// or logging it leaves out the values of Spec.Env; encoding it does not.
type Start struct {
	// Spec is a copy of the caller's, with the ID filled in and the empty modes
	// replaced by what they mean.
	Spec Spec
	// Generation tells starts of one ID apart. Keep Spec.ID and Generation
	// with what is granted: they are what [Runner.Sweep] asks about.
	Generation int64
}

// LogValue implements [slog.LogValuer]: the values of Env are left out.
func (s Start) LogValue() slog.Value {
	return slog.GroupValue(slog.Any("spec", s.Spec), slog.Int64("generation", s.Generation))
}

// Access registers a workload with the identity store, the policies and the CA.
// The application implements it; the guide on writing one has an example.
//
// Grant is called once for each start with a network, and never for one
// without ([NoNetwork]). It must fail for a name in
// s.Spec.Policies that it does not know (wrap [ErrUnknownPolicy]), and must
// make the gateway follow s.Spec.Gateway.TLS. It lists in Grant.Ports those of
// s.Spec.Gateway.Ports that the gateway serves. When it fails it leaves nothing
// granted: the Runner revokes only what Grant returned, so a Grant that panics
// has to clean up itself. Its errors must not quote a token.
//
// An Access is called from several goroutines at once.
type Access interface {
	Grant(ctx context.Context, s Start) (Grant, error)
}
