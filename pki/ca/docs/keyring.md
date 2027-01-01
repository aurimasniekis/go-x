---
title: Seal keys with keyring
weight: 20
summary: "Protect the CA's private keys at rest with the keyring module."
---

The `Manager` takes any `ca.Sealer`. A `keyring.Sealer` is one, so neither
module imports the other.

```go
kekBytes, err := keyring.LoadKEK("/etc/app/kek")
if err != nil {
    return err
}
kek, err := keyring.NewLocalWrapper(kekBytes)
if err != nil {
    return err
}
// keys is a keyring.KeyStore, such as sqlkeystore's.
kr, err := keyring.Load(ctx, keys, kek, []keyring.Purpose{"pki-ca"})
if err != nil {
    return err
}
m, err := ca.New(store, kr.Sealer("pki-ca"))
```

Give the CA a purpose of its own.

- **What is sealed**: the root, issuer and pending request keys, each bound to
  its domain, generation and role. A sealed key copied elsewhere does not
  open (`ErrSeal`).
- **When it fails**: the issuer keys are opened when a domain is loaded, so a
  wrong key ring fails at the first use or `Reload`, not weeks later. Root
  keys are opened only for a renewal or an announcement.
- **Rotating the key-encryption key** (`keyring.RotateWrapper`) does not
  touch the documents.
- **Rotating the purpose** (`kr.Rotate`) affects only keys sealed afterwards.
  There is no resealing of stored CA keys, so do not `Retire` a version of
  this purpose while a generation made under it is still announced, active or
  retiring. A managed root can live for years.
- **Losing the key** loses the CAs: make new ones and distribute their roots.
