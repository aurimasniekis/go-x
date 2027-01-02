package main

import (
	"context"
	"crypto/rand"
	"crypto/x509"
	"errors"
	"fmt"
	"path/filepath"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/credential/core"
	"github.com/aurimasniekis/go-x/keyring"
	"github.com/aurimasniekis/go-x/pki/ca"
	"github.com/aurimasniekis/go-x/pki/sqlstore"
	"github.com/aurimasniekis/go-x/pki/trust"
)

const keyPurposeCA = keyring.Purpose("pki-ca")

var errNoSealer = errors.New("this store holds no key that is kept")

// plainSealer is for the fake upstreams' authority only, which lives in memory
// and protects nothing.
type plainSealer struct{}

func (plainSealer) Seal(_, plaintext []byte) ([]byte, error) { return plaintext, nil }
func (plainSealer) Open(_, sealed []byte) ([]byte, error) {
	if len(sealed) == 0 {
		return nil, errNoSealer
	}
	return sealed, nil
}

// openAuthority makes one certificate authority per tenant. Their keys are
// sealed with a master key that is made for this run: a service keeps its
// master key in a file or a secret store, or every restart loses the CAs.
func (n *Node) openAuthority(ctx context.Context) error {
	master := make([]byte, keyring.KEKSize)
	_, _ = rand.Read(master) // does not fail
	wrapper, err := keyring.NewLocalWrapper(master)
	if err != nil {
		return err
	}
	keys, err := keyring.Load(ctx, keyring.NewMemoryStore(), wrapper, []keyring.Purpose{keyPurposeCA})
	if err != nil {
		return err
	}
	db, err := n.openDurableDB(ctx, filepath.Join(n.dir, "pki.db"))
	if err != nil {
		return err
	}
	if err := sqlstore.Install(ctx, db); err != nil {
		return err
	}
	store, err := sqlstore.New(ctx, db)
	if err != nil {
		return err
	}
	n.authority, err = ca.New(store, keys.Sealer(keyPurposeCA),
		ca.WithRecorder(n.audit.recorder),
		// So that the page can activate a new root at once. Keep it longer
		// than it takes to hand the new bundle to every client and process.
		ca.WithMinAnnounce(0),
	)
	if err != nil {
		return err
	}
	for _, w := range n.workloads {
		// Name constraints: these roots can sign nothing outside example.com.
		_, err := n.authority.Create(ctx, w.tenant, ca.Spec{PermittedDNS: []string{"example.com"}})
		if err != nil && !errors.Is(err, ca.ErrExists) {
			return fmt.Errorf("certificate authority of %s: %w", w.tenant, err)
		}
	}
	return nil
}

// bundle is what the clients of a tenant have to trust now.
func (n *Node) bundle(ctx context.Context, tenant string) (trust.Bundle, error) {
	roots, _, err := n.authority.Roots(ctx, tenant)
	if err != nil {
		return trust.Bundle{}, err
	}
	return trust.New(roots...)
}

func certificatesPEM(certificates []*x509.Certificate) ([]byte, error) {
	b, err := trust.New(certificates...)
	if err != nil {
		return nil, err
	}
	return b.PEM(), nil
}

// Rotate takes one step of a root rotation: "announce" adds a new root to the
// bundle, cross-signed by the old one, "activate" lets it sign, and "retire"
// removes the old one once no certificate under it can still be alive.
func (n *Node) Rotate(ctx context.Context, tenant, step string) error {
	generations, err := n.authority.Generations(ctx, tenant)
	if err != nil {
		return err
	}
	find := func(state ca.State) (int64, error) {
		for i := range generations {
			if generations[i].State == state {
				return generations[i].Number, nil
			}
		}
		return 0, fmt.Errorf("%w: no %s generation", ca.ErrState, state)
	}
	switch step {
	case "announce":
		_, err = n.authority.Announce(ctx, tenant, ca.Spec{})
		return err
	case "activate":
		number, err := find(ca.Announced)
		if err != nil {
			return err
		}
		return n.authority.Activate(ctx, tenant, number)
	case "retire":
		number, err := find(ca.Retiring)
		if err != nil {
			return err
		}
		return n.authority.Retire(ctx, tenant, number)
	}
	return fmt.Errorf("%w: unknown step %q", ca.ErrState, step)
}

// openCredentials binds each tenant's reference to the only host that may
// receive the secret.
func (n *Node) openCredentials() error {
	var bindings []credential.Binding
	for _, w := range n.workloads {
		bindings = append(bindings, credential.Binding{
			Tenant: w.tenant, Ref: "api/token", Hosts: []string{hostAPI},
			Scheme: credential.Bearer, Provider: credential.Static(n.secret.Reveal()),
		})
	}
	var err error
	n.broker, err = credential.New(bindings, credential.WithAudit(n.audit.recorder))
	return err
}

// record writes an event about something done on the page.
func (n *Node) record(ctx context.Context, action, kind, id string) error {
	return n.audit.recorder.Record(context.WithoutCancel(ctx), audit.Event{
		Action: action, Target: audit.Target{Kind: kind, ID: id},
	})
}
