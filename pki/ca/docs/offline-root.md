---
title: Keep the root offline
weight: 30
summary: "Request and Install: the issuer key is made here, and a root this process never sees signs it."
---

With an offline root, the machine that issues certificates holds only an
intermediate's key.

## 1. Ask for an issuer

```go
csr, err := m.Request(ctx, "internal", ca.Spec{Name: "Example Internal"})
if err != nil {
    return err
}
err = os.WriteFile("issuer.csr", csr, 0o600)
```

The key is sealed into the store. Only `Spec.Name` is used: lifetime, path
length and name constraints are decided by whoever signs. A second `Request`
replaces the first.

## 2. Sign it with the root

On the offline machine, for example with OpenSSL. The root must allow a path
length of at least 2, or set none.

```sh
cat > issuer.ext <<'EOF'
basicConstraints = critical, CA:TRUE, pathlen:0
keyUsage = critical, keyCertSign, cRLSign
subjectKeyIdentifier = hash
authorityKeyIdentifier = keyid
nameConstraints = critical, permitted;DNS:internal.example.com
EOF
openssl x509 -req -in issuer.csr -CA root.pem -CAkey root.key \
  -days 90 -extfile issuer.ext -out issuer.pem
```

Leave out `nameConstraints` if the CA has to sign any host.

## 3. Install the answer

```go
root, err := parse("root.pem")
if err != nil {
    return err
}
issuer, err := parse("issuer.pem")
if err != nil {
    return err
}
g, err := m.Install(ctx, "internal", root, []*x509.Certificate{issuer})
```

```go
func parse(path string) (*x509.Certificate, error) {
    raw, err := os.ReadFile(path)
    if err != nil {
        return nil, err
    }
    block, _ := pem.Decode(raw)
    if block == nil {
        return nil, fmt.Errorf("%s: no PEM block", path)
    }
    return x509.ParseCertificate(block.Bytes)
}
```

`Install` checks that the certificate is for the pending key, that it chains
to the root and verifies for server authentication, that every certificate is
a CA, valid now and deep enough, and that no revoked generation had any of
them (a root still shared by another generation aside). In a
new domain the generation is active at once.

## Renewing

The `Manager` cannot renew an issuer whose root it does not have. `Maintain`
reports `ErrExpiring` in the last 30 days of the active issuer (the last third
of a shorter life). Before it expires, repeat the three steps. Each renewal
has a new key: a certificate renewed with the key of a generation that is still
in the bundle is refused, also when you `Adopt` with a KMS or HSM key, so
create a new one there first. The new generation is announced; `Activate` switches to it, and
`Retire` removes the old one a leaf lifetime later. The root stays in the
bundle throughout.

## A leaked issuer

`Revoke` stops this process and those that reload from using the issuer, drops
a pending `Request` (make a new one) and refuses to take the issuer back. **It does not stop clients from trusting it**: they
trust your root, and the root signed that issuer. There is no CRL or OCSP
here, so a leaked issuer under an external root needs a new root, distributed
to every client, unless the root's owner has a revocation that your clients
check.

While a generation that stays in the bundle is below the same intermediate as
the revoked one, a new issuer below that intermediate is refused with
`ErrRevoked`: ask the root's owner for a new intermediate before the remaining
issuer ends.

Rotating the offline root works the same way as renewing. The `Manager` cannot cross-sign
with it, so distribute the new root to every client before you activate.
