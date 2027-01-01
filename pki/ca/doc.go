// Package ca runs certificate authorities, one per trust domain.
//
// A trust domain is a name, such as a tenant or "development". Domains share
// no key, cache entry or root. A managed domain has a root and an issuer
// below it; leaves are signed by the issuer only, and the root key is opened
// to renew the issuer or to announce a new root. An adopted domain hangs
// below somebody else's root.
//
// The main entry points:
//
//   - [New] returns a [Manager] over a [Store] ([Memory], [Dir]) that
//     protects private keys with a [Sealer].
//   - [Manager.Create] makes a managed CA. [Manager.Adopt] takes a CA whose
//     root belongs to somebody else, with its issuer's key or a [Signer];
//     [Manager.Request] and [Manager.Install] make the key here and have the
//     certificate signed elsewhere.
//   - [Manager.Certificate] issues and caches server certificates by host;
//     [Manager.Issue] signs one certificate from a [LeafRequest].
//   - [Manager.Roots] is what clients have to trust.
//   - [Manager.Announce], [Manager.Activate] and [Manager.Retire] rotate the
//     root with overlap, [Manager.Revoke] ends a compromised one
//     ([Manager.RevokeReport] says what it did), and
//     [Manager.Maintain] renews issuers and retires what is due.
//
// A Manager is safe for concurrent use. It keeps what it loaded until
// [Manager.Reload] or [Manager.Maintain] reads it again, or until it reaches
// the maximum age (see [WithMaxStateAge]), so call Maintain periodically, also
// to see what other processes changed. The zero Manager is not usable;
// the zero [Memory] and [Spec] are.
//
// There is no CRL, OCSP or ACME: leaves are short-lived, and a revoked root
// has to leave the clients' trust stores. A leaked issuer below a root that
// belongs to somebody else stays trusted as long as that root is: see
// [Manager.Revoke] and [StillTrustedError]. Keys cannot be reliably erased from
// the memory of a Go process.
//
// The catest package has the conformance suite for a Store and a fake
// external CA.
package ca
