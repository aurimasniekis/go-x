package credential

import (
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
// more, but only if the provider then has a newer version and the body can be
// sent again (no body, or Request.GetBody is set). Otherwise the 401 is
// returned.
//
// It does not follow redirects with a credential: for a request that
// http.Client made to follow one it returns an error wrapping [ErrRedirect].
// Set Client.CheckRedirect to return http.ErrUseLastResponse to receive the
// redirect response. Other errors are those of [Broker.Attach] and of base.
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
		return nil, newError(ErrRedirect, "")
	}
	out := req.Clone(req.Context())
	done, version, err := t.broker.attach(req.Context(), t.tenant, t.ref, out)
	if err != nil {
		closeBody()
		return nil, err
	}
	res, err := t.send(out, done, req)
	if err != nil || res.StatusCode != http.StatusUnauthorized {
		return res, err
	}

	// Look before attaching again, so that a use that will not be sent is not
	// recorded.
	e := t.broker.lookup(t.tenant, t.ref)
	if e == nil {
		return res, nil
	}
	if m, err := t.broker.material(req.Context(), e, t.ref); err != nil || m.Version == version {
		return res, nil //nolint:nilerr // the 401 is the answer when there is no newer credential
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
	done, _, err = t.broker.attach(req.Context(), t.tenant, t.ref, again)
	if err != nil {
		if again.Body != nil {
			_ = again.Body.Close()
		}
		return res, nil
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(res.Body, maxDrain))
	_ = res.Body.Close()
	return t.send(again, done, req)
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
