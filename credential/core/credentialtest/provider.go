package credentialtest

import (
	"context"
	"fmt"
	"io"
	"strconv"
	"sync"

	credential "github.com/aurimasniekis/go-x/credential/core"
	"github.com/aurimasniekis/go-x/redact"
)

// Provider is a fake refreshable credential.Provider over a list of secrets.
// It returns the current one with the version "1", "2", ...; asked with the
// current version as stale, it moves to the next, and with no next one it
// returns an error wrapping credential.ErrUnavailable. It is safe for
// concurrent use. Create it with [New].
type Provider struct {
	mu        sync.Mutex
	secrets   []redact.Secret[string]
	at        int
	calls     int
	refreshes int
	err       error
}

// New returns a Provider of secrets, in order. It panics without one.
func New(secrets ...string) *Provider {
	if len(secrets) == 0 {
		panic("credentialtest: New needs a secret")
	}
	p := &Provider{}
	for _, s := range secrets {
		p.secrets = append(p.secrets, redact.NewSecret(s))
	}
	return p
}

// Format implements fmt.Formatter so that printing a Provider shows none of
// its secrets.
func (p *Provider) Format(f fmt.State, _ rune) { _, _ = io.WriteString(f, "credentialtest.Provider") }

// Material implements credential.Provider.
func (p *Provider) Material(ctx context.Context, stale string) (credential.Material, error) {
	if err := ctx.Err(); err != nil {
		return credential.Material{}, fmt.Errorf("credentialtest: %w", err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.calls++
	if p.err != nil {
		return credential.Material{}, p.err
	}
	if stale == strconv.Itoa(p.at+1) {
		if p.at+1 == len(p.secrets) {
			return credential.Material{}, fmt.Errorf("%w: credentialtest: no newer secret", credential.ErrUnavailable)
		}
		p.at++
		p.refreshes++
	}
	return credential.Material{Secret: p.secrets[p.at], Version: strconv.Itoa(p.at + 1)}, nil
}

// Fail makes every later call return err; nil ends that.
func (p *Provider) Fail(err error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.err = err
}

// Calls returns how many times Material ran.
func (p *Provider) Calls() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.calls
}

// Refreshes returns how many times Material moved to a newer secret.
func (p *Provider) Refreshes() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.refreshes
}
