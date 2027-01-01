package gatewaytest

import (
	"context"
	"errors"
	"net/http"
	"sync"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
)

// Call is one call of a [Decider].
type Call struct {
	Operation gateway.Operation
	First     bool
}

// Decider is a gateway.Decider that answers from a function and records its
// calls. The zero Decider refuses everything.
type Decider struct {
	mu     sync.Mutex
	decide gateway.DeciderFunc
	calls  []Call
}

// NewDecider returns a Decider that answers with decide.
func NewDecider(decide gateway.DeciderFunc) *Decider { return &Decider{decide: decide} }

// Allow returns a Decider that answers every operation with v, allowed.
func Allow(v gateway.Verdict) *Decider {
	v.Allow = true
	return NewDecider(func(context.Context, gateway.Operation, bool) (gateway.Verdict, error) { return v, nil })
}

// Set replaces the function. It does not call Gateway.Invalidate.
func (d *Decider) Set(decide gateway.DeciderFunc) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.decide = decide
}

// Decide records the call and runs the function.
func (d *Decider) Decide(ctx context.Context, op gateway.Operation, first bool) (gateway.Verdict, error) {
	d.mu.Lock()
	d.calls = append(d.calls, Call{Operation: op, First: first})
	decide := d.decide
	d.mu.Unlock()
	if decide == nil {
		return gateway.Verdict{}, nil
	}
	return decide(ctx, op, first)
}

// Calls returns the calls so far, oldest first.
func (d *Decider) Calls() []Call {
	d.mu.Lock()
	defer d.mu.Unlock()
	return append([]Call(nil), d.calls...)
}

// ErrUnknownUser is what [Authenticator] returns for a client it does not know.
var ErrUnknownUser = errors.New("gatewaytest: unknown user")

// Authenticator knows clients by the user name and password of their
// Proxy-Authorization header. The map key is the user name, which is also the
// password.
type Authenticator map[string]gateway.Identity

// Authenticate implements gateway.Authenticator.
func (a Authenticator) Authenticate(_ context.Context, r *http.Request) (gateway.Identity, error) {
	user, password, ok := (&http.Request{Header: http.Header{
		"Authorization": r.Header.Values("Proxy-Authorization"),
	}}).BasicAuth()
	id, known := a[user]
	if !ok || !known || password != user {
		return gateway.Identity{}, ErrUnknownUser
	}
	return id, nil
}
