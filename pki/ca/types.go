package ca

import (
	"context"
	"crypto"
	"crypto/x509"
	"time"
)

// State is where a generation is in its life.
type State string

// The states of a generation.
const (
	Announced State = "announced" // in the bundle, signs nothing
	Active    State = "active"    // signs; exactly one per domain
	Retiring  State = "retiring"  // in the bundle until its last leaf has expired
	Retired   State = "retired"   // out of the bundle, key deleted
	Revoked   State = "revoked"   // compromised: out of the bundle and the cache at once
)

// Generation is one root of a trust domain, with what signs under it. The
// values a [Manager] returns are copies; changing them changes nothing.
type Generation struct {
	Number      int64
	State       State
	Root        *x509.Certificate   // what clients trust
	Issuer      *x509.Certificate   // signs leaves; never the root itself for a managed CA
	Chain       []*x509.Certificate // sent after the leaf: the issuer, then the cross certificate if any
	CreatedAt   time.Time           // when the generation was added, which announces it
	ActivatedAt time.Time           // zero until it was activated
	RetiringAt  time.Time           // zero until another generation replaced it
	// External reports a root that belongs to somebody else: the Manager
	// cannot renew its issuer or cross-sign with it.
	External bool
}

// LeafRequest is what a [Signer] is asked to sign, and what
// [Manager.Issue] takes.
type LeafRequest struct {
	Domain    string
	DNSNames  []string
	IPs       []string // canonical text form
	URIs      []string // for client certificates of services
	Client    bool     // client authentication instead of server authentication
	NotBefore time.Time
	NotAfter  time.Time
	PublicKey crypto.PublicKey // the leaf key never leaves this process
}

// Signer signs leaves somewhere else: a KMS, an HSM service, another process.
// It returns DER certificates, leaf first, without the root. It must refuse a
// request outside its own limits, and be safe for concurrent use.
//
// The Manager verifies what comes back and refuses, with [ErrSigner], a leaf
// with another key or other names, with a validity outside NotBefore and
// NotAfter, with other key usages, not signed by the generation's issuer, or
// followed by a certificate that is not in the generation's chain. The
// certificates it sends to clients after the leaf are the stored chain, not
// the returned one. It is also refused if its subject is more than a common
// name that is one of the requested names, if it has another kind of
// alternative name, or if it lacks the digitalSignature usage.
type Signer interface {
	Sign(ctx context.Context, r LeafRequest) (chain [][]byte, err error)
}

// Sealer protects private keys at rest. keyring's Sealer satisfies it.
// Open must fail when aad differs from what was passed to Seal. Both must be
// safe for concurrent use.
type Sealer interface {
	Seal(aad, plaintext []byte) ([]byte, error)
	Open(aad, sealed []byte) ([]byte, error)
}

// Store keeps one opaque document per trust domain. Implementations must be
// safe for concurrent use; catest.Run checks them.
//
// Load returns a nil document and version 0, without an error, for a domain
// that has none. Save succeeds only if the stored version is still have (0:
// none yet), else it returns [ErrConflict]; each successful Save raises the
// version, which never goes back. Domains lists the domains that have a
// document. Restart the process after restoring a store from a backup.
//
// The store must be trusted for integrity: sealing keeps the private keys
// secret and bound to their place, but does not authenticate the
// certificates and states in the document.
type Store interface {
	Load(ctx context.Context, domain string) (doc []byte, version int64, err error)
	Save(ctx context.Context, domain string, doc []byte, have int64) error
	Domains(ctx context.Context) ([]string, error)
}

// Spec describes a managed CA. The zero Spec is usable.
type Spec struct {
	Name           string        // subject of the root; default: the domain
	RootLifetime   time.Duration // default 2 years
	IssuerLifetime time.Duration // default 30 days
	PermittedDNS   []string      // name constraints; empty: any name
	ExcludedDNS    []string
	// AllowWider lets [Manager.Announce] take a Spec that permits what the
	// active generation does not. It permits only what the Spec says: one that
	// states nothing else still means "as the active generation". That the new
	// CA is wider is written to the audit event.
	AllowWider bool
	// Unconstrained lets [Manager.Announce] make a CA without name constraints
	// after one that has some. PermittedDNS and ExcludedDNS must be empty.
	Unconstrained bool
}

// External is a CA whose root belongs to somebody else. Exactly one of Key and
// Signer is set.
type External struct {
	Root   *x509.Certificate
	Chain  []*x509.Certificate // issuer first
	Key    crypto.Signer       // key of Chain[0]: in memory, KMS or HSM
	Signer Signer
}
