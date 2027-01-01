package ca

import (
	"crypto/x509"
	"fmt"
	"maps"
	"slices"
	"time"
)

// Which keys a bundle accepts is a question about keys, not about positions in
// a chain: a certificate for a key may sit in any generation's chain, and
// whoever stole the key keeps a copy of all of them. So every certificate the
// document knows of is an edge from the key it certifies to the key that
// signed it. Path lengths and constraints are left out: that can only report
// more trust than a client would give.

func keyID(c *x509.Certificate) string { return string(c.RawSubjectPublicKeyInfo) }

type edge struct {
	parent string
	// cross marks a cross certificate this package made.
	cross bool
}

type keyGraph struct {
	up map[string][]edge
	// roots maps the key of a root in the bundle to the generations with it.
	roots map[string][]int64
}

// newKeyGraph reads the certificates of d, leaving out those that have ended.
func newKeyGraph(d *document, certs map[int64]*genCerts, now time.Time) keyGraph {
	k := keyGraph{up: map[string][]edge{}, roots: map[string][]int64{}}
	for i := range d.Gens {
		g := &d.Gens[i]
		c := certs[g.Number]
		if g.trusted() && !c.root.NotAfter.Before(now) {
			k.roots[keyID(c.root)] = append(k.roots[keyID(c.root)], g.Number)
		}
		for j, cert := range c.chain {
			parent := c.root
			if j+1 < len(c.chain) {
				parent = c.chain[j+1]
			}
			if !cert.NotAfter.Before(now) {
				k.up[keyID(cert)] = append(k.up[keyID(cert)], edge{parent: keyID(parent)})
			}
		}
		// The cross certificate may be gone from the document; copies are not.
		if signer := certs[g.CrossFrom]; signer != nil && !earlier(c.root.NotAfter, signer.root.NotAfter).Before(now) {
			k.up[keyID(c.root)] = append(k.up[keyID(c.root)], edge{parent: keyID(signer.root), cross: true})
		}
	}
	return k
}

// reach returns the keys of the bundle's roots that a certificate made with
// key verifies under. Without cross, cross certificates of this package are
// not followed.
func (k keyGraph) reach(key string, cross bool) []string {
	var out []string
	seen := map[string]bool{key: true}
	for queue := []string{key}; len(queue) > 0; queue = queue[1:] {
		at := queue[0]
		if len(k.roots[at]) > 0 {
			out = append(out, at)
		}
		for _, e := range k.up[at] {
			if !seen[e.parent] && (cross || !e.cross) {
				seen[e.parent] = true
				queue = append(queue, e.parent)
			}
		}
	}
	return out
}

// generations returns the numbers of the generations with one of the root
// keys, in ascending order.
func (k keyGraph) generations(roots []string) []int64 {
	var out []int64
	for _, r := range roots {
		out = append(out, k.roots[r]...)
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// ownKeys returns the keys that a revocation of g is about: its issuer, and
// the intermediates and root unless a root in the bundle has the same key,
// which is then trusted in its own right.
func ownKeys(d *document, certs map[int64]*genCerts, g *genRecord) []string {
	c := certs[g.Number]
	keys := []string{keyID(c.chain[0])}
	for _, cert := range append(slices.Clone(c.chain[1:]), c.root) {
		key := keyID(cert)
		if !slices.ContainsFunc(d.Gens, func(o genRecord) bool { return o.trusted() && keyID(certs[o.Number].root) == key }) {
			keys = append(keys, key)
		}
	}
	return keys
}

// revokedKeys maps every key of a revoked generation to its number.
func revokedKeys(d *document, certs map[int64]*genCerts) map[string]int64 {
	out := map[string]int64{}
	for i := range d.Gens {
		if g := &d.Gens[i]; g.State == Revoked {
			for _, key := range ownKeys(d, certs, g) {
				out[key] = g.Number
			}
		}
	}
	return out
}

// stillTrusted says through which generations keys of the revoked ones are
// still accepted, if any. number is the generation the report is about.
func stillTrusted(domain string, d *document, certs map[int64]*genCerts, number int64, revoked []int64, now time.Time) *StillTrustedError {
	k := newKeyGraph(d, certs, now)
	var direct, all []string
	for _, n := range revoked {
		for _, key := range ownKeys(d, certs, d.number(n)) {
			direct = append(direct, k.reach(key, false)...)
			all = append(all, k.reach(key, true)...)
		}
	}
	if len(all) == 0 {
		return nil
	}
	e := &StillTrustedError{Domain: domain, Generation: number, ThroughAll: k.generations(all)}
	// Trust that does not need a cross certificate of ours is the harder one
	// to end, so it is the one to name.
	if through := k.generations(direct); len(through) > 0 {
		e.Through, e.SharedRoot = through[0], true
	} else {
		e.Through = e.ThroughAll[0]
	}
	return e
}

// reusable refuses certificates and keys that must not come back, and chains
// that would let a revoked key verify under a root it does not verify under
// now.
func reusable(c *change, root *x509.Certificate, chain []*x509.Certificate, now time.Time) error {
	if c.st == nil {
		return nil
	}
	revoked := revokedKeys(c.doc, c.st.certs)
	for _, cert := range append(slices.Clone(chain), root) {
		if n, ok := revoked[keyID(cert)]; ok {
			return fmt.Errorf("%w: %q has a key of generation %d", ErrRevoked, cert.Subject, n)
		}
	}
	next := c.doc.next()
	doc := c.doc.clone()
	doc.Gens = append(doc.Gens, genRecord{Number: next, State: Announced})
	certs := maps.Clone(c.st.certs)
	certs[next] = &genCerts{root: root, chain: chain}
	before, after := newKeyGraph(c.doc, c.st.certs, now), newKeyGraph(doc, certs, now)
	for key, n := range revoked {
		trusted := before.reach(key, true)
		for _, r := range after.reach(key, true) {
			if !slices.Contains(trusted, r) {
				return fmt.Errorf("%w: a key of generation %d would become trusted again", ErrRevoked, n)
			}
		}
	}
	for i := range c.doc.Gens {
		g := &c.doc.Gens[i]
		if g.trusted() && keyID(c.st.certs[g.Number].chain[0]) == keyID(chain[0]) {
			return fmt.Errorf("%w: generation %d has this issuer key already", ErrInvalidCA, g.Number)
		}
	}
	return nil
}
