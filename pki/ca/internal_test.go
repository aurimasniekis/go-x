package ca

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/x509"
	"errors"
	"io"
	"testing"
	"time"
)

type held struct{ crypto.Signer }

func (h held) Sign(r io.Reader, d []byte, o crypto.SignerOpts) ([]byte, error) {
	return h.Signer.Sign(r, d, o)
}

type plainSealer struct{}

func (plainSealer) Seal(_, p []byte) ([]byte, error) { return p, nil }
func (plainSealer) Open(_, p []byte) ([]byte, error) { return p, nil }

type refusing struct {
	*Memory

	refuse bool
}

func (r *refusing) Save(ctx context.Context, d string, doc []byte, have int64) error {
	if r.refuse {
		return ErrConflict
	}
	return r.Memory.Save(ctx, d, doc, have)
}

// An adopted key that cannot be stored leaves memory when its generation is
// revoked or retired, and when it was never saved.
func TestAdoptedKeysAreForgotten(t *testing.T) {
	t.Parallel()
	now := time.Now()
	external := func(t *testing.T) External {
		t.Helper()
		rootKey, err := newKey()
		if err != nil {
			t.Fatal(err)
		}
		key, err := newKey()
		if err != nil {
			t.Fatal(err)
		}
		create := func(cert, parent *x509.Certificate, pub crypto.PublicKey) *x509.Certificate {
			der, err := x509.CreateCertificate(rand.Reader, cert, parent, pub, rootKey)
			if err != nil {
				t.Fatal(err)
			}
			out, err := x509.ParseCertificate(der)
			if err != nil {
				t.Fatal(err)
			}
			return out
		}
		tmpl := caTemplate(subject("root", 1), now.Add(-time.Hour), now.Add(100*time.Hour), 2, Spec{})
		root := create(tmpl, tmpl, rootKey.Public())
		issuer := create(caTemplate(subject("issuer", 1), now.Add(-time.Hour), now.Add(100*time.Hour), 0, Spec{}), root, key.Public())
		return External{Root: root, Chain: []*x509.Certificate{issuer}, Key: held{key}}
	}
	store := &refusing{Memory: NewMemory()}
	m, err := New(store, plainSealer{}, WithMinAnnounce(0))
	if err != nil {
		t.Fatal(err)
	}
	remembered := func(want int) {
		t.Helper()
		m.mu.Lock()
		defer m.mu.Unlock()
		if len(m.adopted) != want {
			t.Fatalf("%d keys in memory, want %d", len(m.adopted), want)
		}
	}
	first := external(t)
	store.refuse = true
	if _, err := m.Adopt(t.Context(), "d", first); !errors.Is(err, ErrConflict) {
		t.Fatal(err)
	}
	remembered(0)
	store.refuse = false
	if _, err := m.Adopt(t.Context(), "d", first); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Adopt(t.Context(), "d", external(t)); err != nil {
		t.Fatal(err)
	}
	remembered(2)
	if err := m.Activate(t.Context(), "d", 2); err != nil {
		t.Fatal(err)
	}
	m.now = func() time.Time { return now.Add(26 * time.Hour) }
	if err := m.Retire(t.Context(), "d", 1); err != nil {
		t.Fatal(err)
	}
	remembered(1)
	// Another Manager revokes: a repeated Revoke here forgets the key too.
	other, err := New(store, plainSealer{})
	if err != nil {
		t.Fatal(err)
	}
	if err := other.Revoke(t.Context(), "d", 2, ""); err != nil {
		t.Fatal(err)
	}
	if err := m.Reload(t.Context(), "d"); err != nil {
		t.Fatal(err)
	}
	remembered(1)
	if err := m.Revoke(t.Context(), "d", 2, ""); !errors.Is(err, ErrState) {
		t.Fatal(err)
	}
	remembered(0)
}

// A slot that comes together with the end of the wait is given back.
func TestAcquireAfterCancel(t *testing.T) {
	t.Parallel()
	m, err := New(NewMemory(), plainSealer{}, WithIssueLimit(1))
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	// With a free slot and an ended context either may be picked: try often.
	for range 100 {
		if _, err := m.acquire(ctx, false); !errors.Is(err, context.Canceled) {
			t.Fatalf("acquire = %v, want context.Canceled", err)
		}
		if n := len(m.slots); n != 0 {
			t.Fatalf("%d slots taken", n)
		}
	}
}
