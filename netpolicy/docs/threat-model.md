---
title: Threat model
weight: 10
summary: "What netpolicy defends against (SSRF to internal services, DNS rebinding, redirect and proxy tricks, oversized responses, secrets in errors), what it leaves to you, and why each rule exists."
---

netpolicy is for one situation: your server makes an HTTP request to a
URL that someone else chose. An identity provider's issuer URL entered by a
tenant administrator, a `jwks_uri` inside a discovery document, an OAuth
client ID that is a URL, a webhook target, a link to preview. Whoever chose
the URL may want your server to reach something they cannot reach
themselves.

## What it defends against

| Attack | Defence |
| ------ | ------- |
| A URL pointing at an internal service: `http://10.0.0.5/admin`, `http://localhost:6379`, cloud metadata at `169.254.169.254` | Every address is checked; non-public ranges are refused (see [address rules](addresses.md)) |
| A public-looking name that resolves to an internal address | The check runs on the resolved address, inside the dialer, for every connection attempt |
| DNS rebinding: the name resolves to a public address when checked and an internal one when used | There is no separate "check" lookup: the address checked is the address connected to |
| Disguised addresses: `::ffff:127.0.0.1`, `64:ff9b::a9fe:a9fe`, `64:ff9b:1::a9fe:a9fe`, `2002:7f00:1::`, `2001::5601:5601`, `[fe80::1%25eth0]` | IPv4-mapped, NAT64 `64:ff9b::/96` and 6to4 addresses are judged by the IPv4 address they carry; the NAT64 local-use `64:ff9b:1::/48` can hold IPv4 in several RFC 6052 layouts, so it is never public, is blocked outright if any layout (/48, /56, /64, /96) yields a never-allowed address, and `PrivatePrefixes` must contain every candidate; a Teredo address is never public and is blocked outright if its embedded client address is never allowed; zones are ignored |
| A redirect from a public URL to an internal one | Redirects are never followed |
| An environment proxy that can reach internal hosts, or a proxy that would hide the real destination | No proxy is used, whatever `HTTP_PROXY` says |
| Credentials in the URL (`https://trusted.example@evil.example/`) | URLs with user information are refused |
| Downgrade to plain http, other schemes (`file:`, `gopher:`) | https only, unless you allow http for chosen hosts |
| Huge or endless responses | `Fetch` reads at most `maxBytes`; headers are limited to 64 KiB; the client has a total timeout |
| Secrets leaking through error messages and logs | Errors name only the scheme and host, never the path, query or user information |
| An attacker-controlled discovery document pointing endpoints at another site | `SameSite` lets you require the issuer's registrable domain |

## What it does not do

- **Decide which public hosts are acceptable.** A public address is
  allowed. If only some providers are acceptable, check the host against
  your own list before fetching.
- **Protect requests you send with another client.** Only the client from
  `Policy.Client` checks addresses at dial time. `Fetch` with some other
  client still checks the URL and refuses redirects, but a host name that
  resolves to an internal address gets through. Always pass a policy
  client, or nil to let `Fetch` build one.
- **Protect against a hostile network path.** TLS verification does that;
  keep https.
- **Limit what you do with the response.** Parse it with the same care as
  any untrusted input.
- **Rate-limit.** Fetching on behalf of users can still be used to make
  your server send many requests. Limit how often each user can trigger
  a fetch.
- **Hide whether a host is reachable.** Different errors for "blocked",
  "timed out" and "refused" tell the caller something about the network.
  Return one generic message to untrusted callers and log the details.

## Why the defaults are strict

The zero `Policy` is the configuration you want in production for
attacker-chosen URLs. Each relaxation is a separate, visible field, so a
reviewer can see exactly what a deployment allows:

- `AllowPrivate` is for development and tests, where identity providers
  and webhook receivers run on loopback. Even then unspecified (`0.0.0.0`,
  which reaches the local host on Linux), multicast, reserved,
  link-local and cloud metadata addresses (`169.254.0.0/16`, `fe80::/10`,
  `fd00:ec2::/32`, `100.100.100.200`) stay blocked, so a service on a
  cloud VM cannot be pointed at the instance metadata service.
- `PrivatePrefixes` is for production deployments that must reach known
  internal destinations. Prefer a `/32` or `/128` over `AllowPrivate`. No
  entry, however wide, opens a link-local or metadata address.
- `AllowPrefixes` allows whatever it lists. It is
  also the only way to reach a link-local or metadata address, so never
  list one unless you mean it.
- `AllowHTTP` takes a function of the host so that http can be limited to
  `localhost` in development.
- `ExtraRoots` adds certificate authorities; it never replaces or disables
  verification.
