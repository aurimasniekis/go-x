package credential

import (
	"context"
	"fmt"
	"io"
	"net/http"
)

// maxDrain is how much of a refused response is read to reuse its connection.
const maxDrain = 4 << 10

// Transport returns an http.RoundTripper that attaches the credential tenant
// knows as ref to every request and sends it through base, or
// http.DefaultTransport when base is nil. base verifies TLS and sees the
// secret. The request given to RoundTrip is not changed, and the returned
// response refers to it, not to the copy that carried the secret.
//
// When the upstream answers 401, the transport attaches again and sends once
// more, but only if there is then another secret or [Material.Username] and
// the body can be sent again (no body, or Request.GetBody is set). Otherwise,
// also when the provider fails, the 401 is returned.
// If [Broker.Replace] ran meanwhile, the new binding is asked, and told of the
// refusal when it still holds the refused secret.
//
// With a [Pool] the transport never sends a request again: the answer is
// returned, and the next request takes another member.
//
// base may send a request again by itself, with the same credential. net/http
// does that for an idempotent request (GET, HEAD, OPTIONS, TRACE or one with an
// Idempotency-Key or X-Idempotency-Key header, without a body or with GetBody)
// when a reused connection fails before an answer, which the upstream may
// already have handled. An http.Transport with DisableKeepAlives set reuses no
// connection. Over HTTP/2 net/http also resends what the server says it did not
// process.
//
// It does not follow redirects with a credential: for a request that
// http.Client made to follow one it returns an error wrapping [ErrRedirect].
// Set Client.CheckRedirect to return http.ErrUseLastResponse to receive the
// redirect response. The refusal is audited and observed with the reason
// "redirect". Other errors are those of [Broker.Attach] and of base.
//
// fmt prints the returned value as "credential.Transport" and reads nothing of
// it, so logging it while it or base is in use is safe. In an unexported field
// of your own struct fmt cannot do that and prints the tenant, the reference
// and addresses.
func (b *Broker) Transport(tenant, ref string, base http.RoundTripper) http.RoundTripper {
	if base == nil {
		base = http.DefaultTransport
	}
	return &transport{broker: b, tenant: tenant, ref: ref, base: base}
}

type transport struct {
	broker      *Broker
	tenant, ref string
	base        http.RoundTripper
}

// Format implements [fmt.Formatter] so that printing the transport does not
// follow its pointers: fmt would read base, such as [http.DefaultTransport],
// while other requests write to it, and show the inside of the Broker.
func (t *transport) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "credential.Transport") }

// RoundTrip implements http.RoundTripper.
func (t *transport) RoundTrip(req *http.Request) (*http.Response, error) {
	closeBody := func() {
		if req.Body != nil {
			_ = req.Body.Close()
		}
	}
	// http.Client sets Response on the requests it makes for redirects.
	if req.Response != nil {
		closeBody()
		return nil, t.broker.refuseRedirect(req.Context(), t.tenant, t.ref, req)
	}
	out := req.Clone(req.Context())
	first, err := t.broker.attach(req.Context(), t.tenant, t.ref, out)
	if err != nil {
		closeBody()
		return nil, err
	}
	res, err := t.send(out, first.done, req)
	if err != nil || res.StatusCode != http.StatusUnauthorized || first.member != nil {
		return res, err
	}

	// Look before attaching again, so that a use that will not be sent is not
	// recorded.
	if !t.newMaterial(req.Context(), first) {
		return res, nil
	}
	again := req.Clone(req.Context())
	if req.Body != nil && req.Body != http.NoBody {
		if req.GetBody == nil {
			return res, nil
		}
		body, err := req.GetBody()
		if err != nil {
			return res, nil //nolint:nilerr // the 401 is the answer when the body cannot be replayed
		}
		again.Body = body
	}
	// Replace may have made the binding a pool in between: no replay then.
	second, err := t.broker.attach(req.Context(), t.tenant, t.ref, again, unpooled)
	if err != nil {
		if again.Body != nil {
			_ = again.Body.Close()
		}
		return res, nil
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxDrain))
	_ = res.Body.Close()
	return t.send(again, second.done, req)
}

// newMaterial reports whether another attach would put a secret or user name
// on the request that differs from what the upstream refused in first.
func (t *transport) newMaterial(ctx context.Context, first use) bool {
	e := t.broker.lookup(t.tenant, t.ref)
	if e == nil || e.pool != nil {
		return false
	}
	differs := func() (string, bool, error) {
		m, err := t.broker.material(ctx, e, t.ref)
		if err != nil {
			return "", false, err
		}
		used := first.material
		other := m.Secret.Reveal() != used.Secret.Reveal() || m.Username != used.Username
		return m.Version, other, nil
	}
	version, ok, err := differs()
	if err != nil {
		return false
	}
	if !ok && e != first.entry {
		// Replace swapped the binding and it has the refused secret: tell it.
		e.refuse(version)
		_, ok, err = differs()
	}
	return ok && err == nil
}

// send sends out, reports the status and hides out from the caller.
func (t *transport) send(out *http.Request, done func(int), req *http.Request) (*http.Response, error) {
	res, err := t.base.RoundTrip(out)
	if err != nil {
		done(0)
		return nil, err //nolint:wrapcheck // a RoundTripper passes its base's errors on
	}
	done(res.StatusCode)
	res.Request = req
	return res, nil
}
