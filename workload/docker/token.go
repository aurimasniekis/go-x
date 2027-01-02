package docker

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/workload/bootstrap"
)

// maxToken is the longest token that is handed to a relay.
const maxToken = 4000

type tokenSource = func(context.Context) (string, time.Time, error)

// token asks for a token. The error of the source is not passed on: it may
// quote the token.
func (p *Platform) token(ctx context.Context, source tokenSource) ([]byte, time.Time, error) {
	call, cancel := context.WithTimeout(ctx, p.callTimeout)
	defer cancel()
	type answer struct {
		token   string
		expires time.Time
	}
	got, err := bounded(call, func() (answer, error) {
		token, expires, err := source(call)
		return answer{token, expires}, err
	}, nil)
	token, expires := got.token, got.expires
	switch {
	case ctx.Err() != nil:
		return nil, time.Time{}, fmt.Errorf("docker: gateway token: %w", ctx.Err())
	case err != nil:
		return nil, time.Time{}, fmt.Errorf("%w: Launch.GatewayToken failed", ErrGatewayToken)
	case token == "" || len(token) > maxToken || strings.ContainsAny(token, "\r\n\x00"):
		return nil, time.Time{}, fmt.Errorf("%w: empty, too long or with a line break", ErrGatewayToken)
	case !expires.IsZero() && !expires.After(p.clock.Now()):
		return nil, time.Time{}, fmt.Errorf("%w: expired", ErrGatewayToken)
	}
	return []byte(token), expires, nil
}

// Bounds of the waits between renewals.
const (
	minRenewWait = time.Second
	maxRetryWait = 30 * time.Second
)

// renew replaces the token of the relay before it expires, until the instance
// is closed or broken. When the token has expired and no other one can be had,
// the relay gets an empty one, with which it opens no stream.
func (in *instance) renew(ctx context.Context, source tokenSource, expires time.Time) {
	p := in.p
	wait := max(expires.Sub(p.clock.Now())*2/3, minRenewWait)
	cleared := false
	for {
		select {
		case <-ctx.Done():
			return
		case <-in.broken:
			return
		case <-p.clock.After(wait):
		}
		token, next, err := p.token(ctx, source)
		if err == nil {
			err = in.writeToken(ctx, token)
		}
		if err == nil {
			if next.IsZero() {
				return
			}
			expires, cleared = next, false
			wait = max(expires.Sub(p.clock.Now())*2/3, minRenewWait)
			continue
		}
		if ctx.Err() != nil {
			return
		}
		left := expires.Sub(p.clock.Now())
		// The error is not logged: the engine could quote what was sent.
		p.log.Warn("docker: the gateway token was not renewed", "workload", in.key.id, "expires_in", left)
		wait = min(max(left/4, minRenewWait), maxRetryWait)
		if left <= 0 {
			if !cleared {
				cleared = in.writeToken(ctx, nil) == nil
			}
			wait = maxRetryWait
		}
	}
}

func (in *instance) writeToken(ctx context.Context, token []byte) error {
	return in.p.putFiles(ctx, in.box.filesID, "/relay", map[string][]byte{bootstrap.TokenFile: token})
}
