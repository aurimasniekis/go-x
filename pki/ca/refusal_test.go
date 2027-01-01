package ca_test

import (
	"bytes"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/asn1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	"github.com/aurimasniekis/go-x/pki/ca"
	"github.com/aurimasniekis/go-x/pki/ca/catest"
)

// template returns a signer that puts into the certificate what nobody asked
// for.
func template(f func(*x509.Certificate)) misbehave {
	return func(_ *testing.T, s *catest.Signer) ca.Signer {
		s.Template = f
		return s
	}
}

// san builds a subject alternative name extension with the requested name and
// one more of another kind.
func san(tb testing.TB, extra asn1.RawValue) func(*x509.Certificate) {
	tb.Helper()
	value, err := asn1.Marshal([]asn1.RawValue{
		{Class: asn1.ClassContextSpecific, Tag: 2, Bytes: []byte("a.test")}, extra,
	})
	must(tb, err)
	return func(c *x509.Certificate) {
		c.ExtraExtensions = append(c.ExtraExtensions, pkix.Extension{Id: asn1.ObjectIdentifier{2, 5, 29, 17}, Value: value})
	}
}

func TestRemoteSignerExtrasRefused(t *testing.T) {
	t.Parallel()
	registered := asn1.RawValue{Class: asn1.ClassContextSpecific, Tag: 8, Bytes: []byte{42, 3}}
	tests := map[string]func(*x509.Certificate){
		"CA":                func(c *x509.Certificate) { c.IsCA = true },
		"may sign":          func(c *x509.Certificate) { c.KeyUsage |= x509.KeyUsageCertSign },
		"may sign CRLs":     func(c *x509.Certificate) { c.KeyUsage |= x509.KeyUsageCRLSign },
		"no signing usage":  func(c *x509.Certificate) { c.KeyUsage = x509.KeyUsageKeyEncipherment },
		"email name":        func(c *x509.Certificate) { c.EmailAddresses = []string{"a@a.test"} },
		"unknown usage":     func(c *x509.Certificate) { c.UnknownExtKeyUsage = []asn1.ObjectIdentifier{{1, 2, 3}} },
		"any usage":         func(c *x509.Certificate) { c.ExtKeyUsage = append(c.ExtKeyUsage, x509.ExtKeyUsageAny) },
		"another CN":        func(c *x509.Certificate) { c.Subject = pkix.Name{CommonName: "admin"} },
		"more of a subject": func(c *x509.Certificate) { c.Subject = pkix.Name{CommonName: "a.test", Organization: []string{"x"}} },
		"organization only": func(c *x509.Certificate) { c.Subject = pkix.Name{Organization: []string{"a.test"}} },
		"registered ID":     san(t, registered),
	}
	for name, f := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			s := newSigner(t)
			adoptSigner(t, e.m, s, template(f)(t, s))
			_, err := e.m.Certificate(t.Context(), "d", "a.test")
			wantErr(t, err, ca.ErrSigner)
		})
	}
	// A Kelvin sign is not a k, though Unicode folds the two together.
	t.Run("look-alike CN", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		s := newSigner(t)
		cn := string(rune(0x212A)) + ".test"
		adoptSigner(t, e.m, s, template(func(c *x509.Certificate) { c.Subject = pkix.Name{CommonName: cn} })(t, s))
		_, err := e.m.Certificate(t.Context(), "d", "k.test")
		wantErr(t, err, ca.ErrSigner)
	})
	// The requested name as common name is fine, in any case of letters.
	t.Run("requested CN", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		s := newSigner(t)
		adoptSigner(t, e.m, s, template(func(c *x509.Certificate) { c.Subject = pkix.Name{CommonName: "A.test"} })(t, s))
		certificate(t, e.m, "d", "a.test")
	})
}

// Adopt refuses what would only fail once it is active.
func TestAdoptRefusesUnusableChains(t *testing.T) {
	t.Parallel()
	root := makeCA(t, "root", 3, nil, nil)
	other := makeCA(t, "another root", 3, nil, nil)
	renamed := testCA{cert: &x509.Certificate{}, key: root.key}
	*renamed.cert = *root.cert
	renamed.cert.RawSubject = other.cert.RawSubject

	tests := map[string]testCA{
		"client authentication only": customCA(t, root, func(c *x509.Certificate) {
			c.ExtKeyUsage = []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}
		}),
		"issuer name is not the subject": customCA(t, renamed, func(*x509.Certificate) {}),
		"unknown critical extension": customCA(t, root, func(c *x509.Certificate) {
			c.ExtraExtensions = []pkix.Extension{{Id: asn1.ObjectIdentifier{1, 2, 3}, Critical: true, Value: []byte{5, 0}}}
		}),
		"not a CA": customCA(t, root, func(c *x509.Certificate) {
			c.IsCA, c.MaxPathLenZero = false, false
		}),
		"may not sign certificates": customCA(t, root, func(c *x509.Certificate) {
			c.KeyUsage = x509.KeyUsageDigitalSignature
		}),
	}
	// The message says what is wrong, which the verification that follows
	// these checks would not.
	reasons := map[string]string{
		"client authentication only":     "does not verify for servers",
		"issuer name is not the subject": "does not name the next certificate",
		"unknown critical extension":     "clients may refuse",
		"not a CA":                       "is not a CA",
		"may not sign certificates":      "may not sign certificates",
	}
	for name, issuer := range tests {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			e := newEnv(t)
			_, err := e.m.Adopt(t.Context(), "d", ca.External{Root: root.cert, Chain: chain(issuer.cert), Key: issuer.key})
			wantErr(t, err, ca.ErrInvalidCA)
			if err == nil || !strings.Contains(err.Error(), reasons[name]) {
				t.Errorf("error = %v, want one about %q", err, reasons[name])
			}
		})
	}
	// A root that is not self-signed is not a root.
	t.Run("root not self-signed", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		middle := makeCA(t, "middle", 2, &root, nil)
		issuer := makeCA(t, "issuer", 0, &middle, nil)
		_, err := e.m.Adopt(t.Context(), "d", ca.External{Root: middle.cert, Chain: chain(issuer.cert), Key: issuer.key})
		wantErr(t, err, ca.ErrInvalidCA)
		if err == nil || !strings.Contains(err.Error(), "not self-signed") {
			t.Errorf("error = %v", err)
		}
	})
}

// The limits of a managed chain, which the final verification of a leaf would
// not miss.
func TestManagedPathLengths(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	spec := ca.Spec{RootLifetime: 100 * time.Hour, PermittedDNS: []string{"a.test"}}
	first := create(t, e.m, "d", spec)
	if first.Issuer.MaxPathLen != 0 || !first.Issuer.MaxPathLenZero {
		t.Errorf("issuer path length = %d", first.Issuer.MaxPathLen)
	}
	next, err := e.m.Announce(t.Context(), "d", ca.Spec{RootLifetime: 1000 * time.Hour, PermittedDNS: []string{"b.a.test"}})
	must(t, err)
	cross := next.Chain[1]
	if cross.MaxPathLen != 1 || !cross.NotAfter.Equal(first.Root.NotAfter) ||
		len(cross.PermittedDNSDomains) != 1 || cross.PermittedDNSDomains[0] != "b.a.test" || !cross.PermittedDNSDomainsCritical {
		t.Errorf("cross certificate: path length %d, ends %s, permits %v", cross.MaxPathLen, cross.NotAfter, cross.PermittedDNSDomains)
	}
}

// A leaf ends with the certificate of the chain that ends first.
func TestLeafEndsWithTheChain(t *testing.T) {
	t.Parallel()
	root := makeCA(t, "root", 3, nil, nil)
	middle := customCA(t, root, func(c *x509.Certificate) {
		c.MaxPathLen, c.MaxPathLenZero, c.NotAfter = 1, false, start.Add(2*time.Hour)
	})
	issuer := makeCA(t, "issuer", 0, &middle, nil)
	e := newEnv(t)
	_, err := e.m.Adopt(t.Context(), "d", ca.External{Root: root.cert, Chain: chain(issuer.cert, middle.cert), Key: issuer.key})
	must(t, err)
	if got := certificate(t, e.m, "d", "a.test").Leaf.NotAfter; !got.Equal(start.Add(2 * time.Hour)) {
		t.Errorf("leaf ends %s", got)
	}
}

func TestMaintainAnnouncedIssuer(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	create(t, e.m, "d", ca.Spec{})
	before := announce(t, e.m, "d")
	e.clock.Advance(16 * 24 * time.Hour)
	must(t, e.m.Maintain(t.Context()))
	gens, err := e.m.Generations(t.Context(), "d")
	must(t, err)
	if gens[1].Issuer.Equal(before.Issuer) {
		t.Error("the announced generation kept its old issuer")
	}
}

func TestActivateExpiredRoot(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	create(t, e.m, "d", ca.Spec{})
	_, err := e.m.Announce(t.Context(), "d", ca.Spec{RootLifetime: time.Hour, IssuerLifetime: time.Hour})
	must(t, err)
	e.clock.Advance(2 * time.Hour)
	wantErr(t, e.m.Activate(t.Context(), "d", 2), ca.ErrExpired)
}

func TestMaintainReportsExpiry(t *testing.T) {
	t.Parallel()
	t.Run("external issuer", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		s := newSigner(t) // the issuer ends after a year
		adoptSigner(t, e.m, s, s)
		e.clock.Advance(334 * 24 * time.Hour)
		must(t, e.m.Maintain(t.Context()))
		e.clock.Advance(2 * 24 * time.Hour)
		wantErr(t, e.m.Maintain(t.Context()), ca.ErrExpiring)
		e.clock.Advance(40 * 24 * time.Hour)
		wantErr(t, e.m.Maintain(t.Context()), ca.ErrExpired)
	})
	t.Run("managed root", func(t *testing.T) {
		t.Parallel()
		e := newEnv(t)
		create(t, e.m, "d", ca.Spec{})
		e.clock.Advance(699 * 24 * time.Hour)
		must(t, e.m.Maintain(t.Context()))
		e.clock.Advance(5 * 24 * time.Hour)
		wantErr(t, e.m.Maintain(t.Context()), ca.ErrExpiring)
	})
}

// recording keeps what was sealed, before and after.
type recording struct {
	*catest.Sealer

	plain, sealed [][]byte
}

func (r *recording) Seal(aad, p []byte) ([]byte, error) {
	out, err := r.Sealer.Seal(aad, p)
	r.plain, r.sealed = append(r.plain, bytes.Clone(p)), append(r.sealed, bytes.Clone(out))
	return out, err
}

// No error and no audit event holds a key, sealed or not. The package logs
// nothing.
func TestNoKeysInErrorsOrEvents(t *testing.T) {
	t.Parallel()
	events := &sink{}
	sealer := &recording{Sealer: catest.NewSealer()}
	store := &racing{Memory: ca.NewMemory()}
	clock := newClock()
	opts := []ca.Option{ca.WithClock(clock.Now), ca.WithRecorder(audit.New(events)), ca.WithRetireCheck(confirm)}
	m, err := ca.New(store, sealer, opts...)
	must(t, err)
	ctx := t.Context()
	var texts []string
	note := func(err error) {
		if err != nil {
			texts = append(texts, err.Error(), fmt.Sprintf("%+v", err))
		}
	}

	create(t, m, "d", ca.Spec{})
	certificate(t, m, "d", "a.test")
	_, err = m.RenewIssuer(ctx, "d")
	must(t, err)
	announce(t, m, "d")
	clock.Advance(time.Minute)
	must(t, m.Activate(ctx, "d", 2))
	clock.Advance(26 * time.Hour)
	must(t, m.Retire(ctx, "d", 1))
	csr, err := m.Request(ctx, "r", ca.Spec{})
	must(t, err)
	root, issuer := signRequest(t, csr, clock.Now())
	_, err = m.Install(ctx, "r", root, chain(issuer))
	must(t, err)
	s := newSigner(t)
	_, err = m.Adopt(ctx, "x", ca.External{Root: s.Root, Chain: chain(s.Issuer), Key: s.IssuerKey})
	must(t, err)
	store.failSave = true
	note(m.Revoke(ctx, "d", 2, "test"))
	store.failSave = false
	must(t, m.Reload(ctx, "d"))
	announce(t, m, "d")
	note(m.Revoke(ctx, "d", 3, "test"))

	// Errors around the keys: a wrong sealer, a moved key, a broken document.
	other, err := ca.New(store, catest.NewSealer(), opts...)
	must(t, err)
	note(other.Reload(ctx, "d"))
	editDocument(t, store, "x", func(doc map[string]any) {
		raw, _, err := store.Load(ctx, "r")
		must(t, err)
		var from map[string]any
		must(t, json.Unmarshal(raw, &from))
		genDoc(doc, 0)["issuer_key"] = genDoc(from, 0)["issuer_key"]
	})
	note(m.Reload(ctx, "x"))
	editDocument(t, store, "r", func(doc map[string]any) { doc["extra"] = genDoc(doc, 0)["issuer_key"] })
	note(m.Reload(ctx, "r"))
	note(m.Maintain(ctx))
	_, err = m.Certificate(ctx, "x", "a.test")
	note(err)

	all, err := json.Marshal(events.events)
	must(t, err)
	texts = append(texts, string(all), fmt.Sprintf("%v", events.events))
	if len(texts) < 10 || len(sealer.plain) < 5 {
		t.Fatalf("only %d texts and %d keys collected", len(texts), len(sealer.plain))
	}
	haystack := strings.Join(texts, "\n")
	secrets := append(append([][]byte{}, sealer.plain...), sealer.sealed...)
	for _, der := range sealer.plain {
		key, err := x509.ParsePKCS8PrivateKey(der)
		must(t, err)
		d, err := x509.MarshalPKCS8PrivateKey(key)
		must(t, err)
		secrets = append(secrets, d)
	}
	for _, secret := range secrets {
		// Any part of it, in the forms a formatted error or JSON would show.
		for i := 0; i+16 <= len(secret); i += 16 {
			part := secret[i : i+16]
			if i == 0 {
				continue // the DER header is the same for every key
			}
			for _, form := range []string{
				string(part), hex.EncodeToString(part), strings.Trim(fmt.Sprintf("%v", part), "[]"),
				base64.StdEncoding.EncodeToString(secret[i : i+15]),
			} {
				if strings.Contains(haystack, form) {
					t.Fatalf("key bytes at %d show up in an error or an event", i)
				}
			}
		}
		if strings.Contains(haystack, base64.StdEncoding.EncodeToString(secret)) {
			t.Fatal("a whole key shows up in an error or an event")
		}
	}
}

func TestStoredSpecNames(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	create(t, e.m, "d", ca.Spec{
		Name: "n", RootLifetime: 100 * time.Hour, IssuerLifetime: 10 * time.Hour,
		PermittedDNS: []string{"a.test"}, ExcludedDNS: []string{"b.a.test"},
	})
	editDocument(t, e.store, "d", func(doc map[string]any) {
		spec, _ := genDoc(doc, 0)["spec"].(map[string]any)
		for _, name := range []string{"name", "root_lifetime", "issuer_lifetime", "permitted_dns", "excluded_dns"} {
			if _, ok := spec[name]; !ok {
				t.Errorf("stored spec has no %s: %v", name, spec)
			}
		}
	})
}
