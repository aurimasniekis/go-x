---
title: Controlled access for untrusted programs
weight: 6
summary: "Run an untrusted program, such as an AI agent, so that it reaches only what policy allows: which module does what, what is trusted, what is guaranteed and what is not."
---

This page is for somebody who wants to run a program they do not trust, such
as an AI agent, so that it reaches only what policy allows. It helps you judge
whether these modules are enough.

They are libraries, not a product. You write the program that wires them
together, the login, the pages and the operations. All are pre-1.0: the
statements here are about the code on the main branch when the page was
written. The linked guide is the reference for the version you use.

The whole design rests on two things:

- **Isolation.** The program must have no route except the gateway. A policy
  does nothing for a program that can go around it.
- **The gateway.** Everything the program reaches goes through it, and it
  decides each time.

The [egressgateway example](../examples/egressgateway.md) puts most of these
modules together. Its README lists which test shows which behaviour, and what
to do differently in production.

## Who owns what

| Module | Owns | Stays yours |
| ------ | ---- | ----------- |
| [workload/core](../modules/workload/core/_index.md) | the start and end of an isolated workload: grant, prepare, start, revoke, remove | the `Access` that registers it, who may start what, calling `Sweep` |
| [workload/isolation](../modules/workload/isolation/_index.md) | the named guarantees, the report, the refusal, the probe | which guarantees you waive, and why |
| [workload/docker](../modules/workload/docker/_index.md) | those guarantees on a Docker Engine, checked and watched | the engine, its host and its settings, CPU and disk limits |
| [workload/bootstrap](../modules/workload/bootstrap/_index.md) | the helper binary inside and beside the workload | building it and trusting where it came from |
| [workload/identity](../modules/workload/identity/_index.md) | single-use enrollment and renewable, revocable leases | what is true about a workload, who may create or revoke it |
| [network/relay](../modules/network/relay/_index.md) | carrying the workload's connections to the gateway with a token | keeping the token from the workload |
| [network/dns](../modules/network/dns/_index.md) | answering names with addresses your function chooses | that function, and recording lookups |
| [gateway/core](../modules/gateway/core/_index.md) | the proxy: identify, decide, inspect TLS, attach credentials, record, cut | listeners, server timeouts, the authenticator, calling `Invalidate` and `Disconnect` |
| [network/egress](../modules/network/egress/_index.md) | the decider: rules, emergency document, approvals, credential references | the rules, their loaders, the classifier |
| [policy/core](../modules/policy/core/_index.md) | compiling and evaluating rules | what goes into the input |
| [policy/live](../modules/policy/live/_index.md) | the loaded version, refused when too old | the maximum age |
| [policy/revisions](../modules/policy/revisions/_index.md) | numbered document versions, activation, rollback, following over HTTP | who may publish, authentication, TLS, auditing changes |
| [approval/core](../modules/approval/core/_index.md) | approval of one exact operation, used a set number of times | who the approvers are, authenticating them, the page |
| [credential/core](../modules/credential/core/_index.md) | attaching a secret only for the hosts it is bound to | the secret store, narrow upstream tokens |
| [pki/ca](../modules/pki/ca/_index.md) | certificate authorities per trust domain, rotation, revocation | sealing keys, backups, distributing roots |
| [pki/trust](../modules/pki/trust/_index.md) | trust files and variables for programs | programs that read neither |
| [audit](../modules/audit/_index.md) | the event model and recorder | which actions you record yourself |
| [auditbuffer](../modules/auditbuffer/_index.md) | a durable local buffer in front of a remote audit store | the remote store, alerting |
| [auditchain](../modules/auditchain/_index.md) | a tamper-evident audit log in SQLite | exporting the chain head elsewhere |

## The path of one request

This is an HTTPS request of a program that knows of no proxy. A program that
uses `HTTPS_PROXY` differs only in how it arrives: see
[transparent access](../modules/gateway/core/transparent.md).

Before it, `workload/core` asked your `Access` for a lease token and CA
roots, and the platform checked the isolation before it started the program.

```mermaid
sequenceDiagram
    participant W as Workload
    participant R as Relay
    participant G as Gateway
    participant D as Decider and stores
    participant U as Upstream
    W->>R: DNS query for a name
    R->>G: stream with the lease token
    G->>D: is this name allowed?
    G-->>W: the relay's address, or nothing
    W->>R: TCP to port 443
    R->>G: TLS 1.3 stream with the token
    G->>D: who holds this token?
    W->>G: ClientHello with the server name
    G->>D: may this connection exist?
    G->>D: certificate for the name
    G->>D: record gateway.allow for the connection
    W->>G: request inside TLS
    G->>D: may this request run? spend an approval
    G->>D: record gateway.allow
    G->>D: attach the credential, record credential.use
    G->>U: request, address checked, TLS verified
    U-->>G: response
    G-->>W: response
    G->>D: record gateway.end or gateway.cancel
    Note over G,D: the connection gets its own end record when it closes
```

| Decision | Made by | Recorded as |
| -------- | ------- | ----------- |
| May this workload start? | the [platform's report](../modules/workload/isolation/guarantees.md) | nothing; the report is on the workload, a refusal is the error |
| Who is the workload? | your `Access` with [workload/identity](../modules/workload/identity/enrollment.md) | `workload.*` events, with `WithAudit` |
| Is this name answered? | your [DNS handler](../modules/network/dns/answers.md), which may ask `egress` `Resolve` | nothing, unless your handler records |
| Is this stream let in, and whose is it? | the [relay authorizer](../modules/network/relay/gateway.md) and the gateway's [authenticator](../modules/gateway/core/running.md) | a refusal here is not recorded by the modules |
| May this connection and this request run? | [gateway/core](../modules/gateway/core/decisions.md) asking [egress](../modules/network/egress/rules.md) | `gateway.deny`, or `gateway.allow` with the rules' revision |
| Is it approved? | [approval/core](../modules/approval/core/enforcing.md), spent at use | `approval.*` events, with `WithRecorder` |
| May this secret go to this host? | [credential/core](../modules/credential/core/security.md) | `credential.use`, with `WithAudit` |
| Is the address reachable? | the gateway's [network policy](../modules/gateway/core/running.md) | `gateway.end` with `address_blocked` |
| Which rules are active? | [policy/revisions](../modules/policy/revisions/versions.md) activation | nothing; record it in your application |

## Trust boundaries

| Part | Trusted with | Who controls it gets |
| ---- | ------------ | -------------------- |
| Workload | nothing | everything policy allows its identity, including the use of credentials it never sees. It can also try to exhaust shared things: [credential pools](../modules/credential/core/pools.md), pending approvals, the audit buffer |
| Relay | its lease token, and the destination address of each connection | the token, so the workload's rights from wherever the gateway listener is reachable, for as long as the lease is renewed and not revoked. It can claim any address and port, and can read and change what the workload sends unencrypted, such as DNS and plain HTTP. Its container also has an uplink network, so code in it can connect wherever that network goes |
| Gateway process | plaintext of inspected traffic, credentials, CA signing, decisions, audit writing | all of that: every secret it can attach, a certificate for any name its CA permits, and any destination its host can reach. With a managed CA it can open the sealed root key too: treat it as a leaked CA key. An [offline root](../modules/pki/ca/offline-root.md) limits that to the issuer |
| Policy store | what the rules are | any rules, and lifting an emergency document. Activation validates writes made through the module only. The [digest does not stop a writer](../modules/policy/revisions/versions.md). A follower trusts its server the same way |
| Identity and approval stores | who holds a lease, what was approved | new or revived leases and approvals |
| CA store and sealing key | the CA keys | with write access to the store alone, it can [add a root of its own](../modules/pki/ca/_index.md). With a CA key, it can impersonate any name the CA's constraints allow (any name if none) to clients that trust it |
| Your `Access`, admin pages, publishers | facts about workloads, who may publish, approve and revoke | whatever they can do. No module authenticates your operators |
| Container engine | creating and watching workloads | [every workload on the engine](../modules/workload/docker/running.md), and the relay tokens. With a rootful engine, the host too |
| Host and kernel | everything above that runs on it | everything above that runs on it |
| Audit store | keeping records | the history. See [what the chain detects](../modules/auditchain/verify-and-prune.md) |

Keep the gateway, the stores and your pages where workloads cannot reach
them, except through the gateway's own listeners.

## What is guaranteed

Each statement holds with the conditions written beside it.

### Missing or stale policy refuses

- No authenticator, no decider, an error or an empty verdict refuses
  ([gateway/core](../modules/gateway/core/_index.md)).
- With `egress`, rules or an emergency document that are missing, or older
  than their maximum age, refuse every decision. Open flows end at their next
  re-decision ([running egress](../modules/network/egress/operating.md)).
- The maximum age is 1 minute by default. A cut-off process goes on with its
  old rules until then ([freshness](../modules/policy/live/freshness.md)).
  The age rests on the process's clock.
- A new document that does not compile is not used. The old one is served
  until it is too old, then everything is refused
  ([following](../modules/policy/revisions/following.md)).

A decider or loader of your own has to do the same. The gateway cannot tell
that your rules are old.

### No automatic passthrough

- No tunnel exists unless the verdict says `Passthrough`. A failed inspection
  never becomes a tunnel. The default mode also needs a configured exception
  ([TLS modes](../modules/gateway/core/decisions.md#tls-modes)).
- Forwarded ports are tunnels, and need the same permission.
- Other modes tunnel more, by your choice. Give `egress` the same mode as the
  gateway: nothing checks that they agree, and one mismatch tunnels
  destinations that no rule asks about
  ([inspection](../modules/network/egress/inspection.md#set-the-mode-twice)).

### Credentials are not in the workload

- The gateway adds the secret to the request it sends upstream, after the
  decision. The broker attaches it only to an https request for a bound host,
  on any port of that host
  ([security](../modules/credential/core/security.md)).
- The client's own credential headers are removed, unless the verdict keeps
  them. Only
  [listed headers](../modules/gateway/core/decisions.md#what-is-normalized-or-refused)
  are known. A credential in a query or body is not removed.
- A credential is not used when its use cannot be recorded, unless you opt out
  ([audit](../modules/gateway/core/decisions.md#audit-and-metrics)).
- **An upstream that echoes the request gives the secret to the workload.**
  Bind only to hosts that do not. Nothing inspects responses for it.

### Approvals are checked again at use

- The rules are evaluated again when the request is retried, and the approval
  is spent then. It covers the identity, method, URL, body hash and credential,
  among others, and **not the headers the client sends**
  ([egress approvals](../modules/network/egress/rules.md#approvals)).
- It works at most as often as it has uses, not exactly once
  ([approval/core](../modules/approval/core/_index.md)).
- A re-decision cuts a running request whose approval no longer meets the
  rules ([limits](../modules/network/egress/operating.md#limits)).
- Group membership is asked at the vote, not at use. Removing a person does
  not undo a vote: use `Revoke`.
- With SQLite's default `synchronous=NORMAL`, a power loss can make a spent
  use available again ([storage](../modules/approval/core/storage.md)).

### Isolation is checked, not assumed

- A workload starts only when every guarantee your profile demands was shown,
  by read-back configuration or a probe
  ([guarantees](../modules/workload/isolation/guarantees.md),
  [Docker](../modules/workload/docker/isolation.md)).
- A workload whose isolation is lost or cannot be confirmed is stopped. On
  Docker, a change the engine sends no event for is found at the next
  read-back, every 10 seconds by default.
- The watch covers the engine's objects. A changed setting of the host is
  seen only by a later preflight, which is cached for 10 minutes. Running
  workloads are not stopped for it.
- The stop can fail (`ErrStopUnconfirmed`). **A process of yours that has
  died stops nothing.** Call `Sweep` when it is back.

### Revocation, and how long it takes

Times are the defaults. Nothing takes back bytes that were already sent.

| You revoke | Do | New work | Open work |
| ---------- | -- | -------- | --------- |
| a rule | activate, then `Invalidate` (a [`Live`](../modules/policy/revisions/following.md) calls it) | refused once the process has loaded it: at its next poll, sooner with a hint or long polling | decided again and cut; the [guide](../modules/gateway/core/revocation.md#timing) gives 60 s after `Invalidate` as the worst case, plus 1 min if the call was lost |
| a rule, and the process cannot load | nothing to send it | refused after the maximum age | cut at the re-decision then |
| a lease | `identity` revoke, then `Disconnect` on **every** gateway | refused at once | `Disconnect` cuts at once. Without it, until the lease expiry the gateway read (at most 15 min), and only if your authenticator sets `ExpiresAt` |
| an approval with uses left | `Manager.Revoke`, then `Invalidate` | refused | cut at the re-decision. A used-up one cannot be revoked: use a rule or `Disconnect` |
| a credential binding | `Broker.Replace`, then `CutWhere`, on every gateway | refused | cut at once |
| a CA generation | `Revoke`, `Reload` elsewhere, then `CutWhere` on every gateway | none from it once reloaded; a cut-off process issues for up to 24 h | clients trust the old root until they read their trust again |

- The gateway authenticates a connection, not each request inside an
  inspected one. After a lease is revoked, an open inspected connection takes
  new requests until it is disconnected or expires. Your rules still judge
  them.
- [`WithOnRevoke`](../modules/workload/identity/enrollment.md#revoking-and-closing-connections)
  reports revocations made through that one `Manager`. Another process has to
  find out by itself.
- `Disconnect` takes the exact identity string. Build it one way everywhere.
- The relay checks a token when a stream opens. An open DNS stream is not
  checked again; ask for the identity on each query, as in
  [Writing an Access](../modules/workload/core/access.md#the-gateways-side).
- A revocation can fail. Repeat it until it succeeds.

The full rules are in [revocation](../modules/gateway/core/revocation.md).

### Audit modes, and what can be lost

With `egress`, the gateway requires the record of the start for operations
that use a credential or an approval, and for rules with `audit.require`.
Without it they are refused. **Every other operation runs**, and a lost record
is only counted (`Stats().AuditLost`). The records of the end and of refusals
are best effort for all operations. Some things are never recorded: refusals of
unknown clients and `too_many_flows`.

What "recorded" means depends on the sink. With
[auditbuffer](../modules/auditbuffer/operations.md):

| Mode | The operation waits for | Lost when |
| ---- | ----------------------- | --------- |
| delivered | the remote store | the store loses it. A refused operation may still leave its event, sent later |
| stored (default) | a synced local write | the local disk is lost before delivery, or an event is discarded |
| best effort (the error is ignored) | the same, by its level | also when it is not stored: full buffer, failed write. A gap event has the count, unless the process restarts first |

Other records:

| Source | If it cannot be written |
| ------ | ----------------------- |
| [credential](../modules/credential/core/security.md#audit) use | refused, unless `WithBestEffortAudit` |
| [approval](../modules/approval/core/storage.md#audit) request, approving vote, use | refused, unless `AuditBestEffort`; rejections and revocations go on; expiry has no event |
| [identity](../modules/workload/identity/enrollment.md#auditing) enrollment and renewal | refused, unless `WithBestEffortAudit`; revocations go on; refused attempts are not recorded |
| [CA](../modules/pki/ca/_index.md) lifecycle | the change does not happen; issued certificates are only counted unless `WithStrictAudit` |
| policy activation, DNS, relay | not recorded by the modules |

All of these record nothing without a recorder. [auditchain](../modules/auditchain/verify-and-prune.md)
detects edited, deleted and reordered events. It does not detect a rewrite of
the whole chain, or removal of the newest events, unless you export its head
somewhere the writer cannot reach.

## What is not guaranteed

- **Kernel and engine escapes.** A container shares the host's kernel. A
  kernel or runtime vulnerability is outside every check here.
- **The engine's host.** On Docker, `network.no_host` is never reported
  enforced, so you have to waive it. A workload can send datagrams that reach
  services on the host unless the host is set up against it:
  [what to set](../modules/workload/docker/_index.md).
- **Allowed destinations that leak data.** A destination that accepts data can
  receive any data, in a body, a path, a query or a name. Rules do not see
  bodies or headers. Allow little: methods and paths, not only hosts.
- **Passthrough.** A [tunnel](../modules/gateway/core/limits.md#passthrough-honestly)
  shows the host, port, time and byte counts. The name is what the client
  claims. Inside it the client can ask a shared front end for another site,
  or speak any protocol. No credential can be attached.
- **WebSocket messages.** They are copied, not inspected.
- **Covert channels.** Nothing here looks for data hidden in timing, sizes,
  names asked or the order of allowed requests.
- **Pinned or built-in certificates.** Such programs cannot be inspected. The
  connection fails, unless a tunnel exception and a rule both ask for a
  tunnel ([limits](../modules/gateway/core/limits.md),
  [trust](../modules/pki/trust/_index.md)).
- **Fixed IP addresses.** A program that connects to an address gets nowhere,
  on purpose. The explicit proxy refuses addresses too, unless
  `WithIPLiterals` is set. Use a name, or a
  [forwarded port](../modules/gateway/core/transparent.md#forwarded-ports).
- **Other protocols.** No UDP beyond DNS to the gateway, and no HTTP/3.
- **Root on the host**, and anybody who controls the engine, can read tokens,
  keys and traffic, and change the isolation or the program that checks it.
- **Differences between engines.** Only [some Docker Engine setups are
  verified](../modules/workload/docker/_index.md#compatibility). Rootless and
  remote engines and other versions are not run in CI. arm64 has not run
  anywhere. Other runtimes and look-alike APIs are unsupported. A report
  describes one engine at one time.
- **Resources.** CPU and disk are not limited. Memory is limited only if you
  ask.
- **The helper binary** is not signed. Its checksums find damage, not who
  built it.

## Before production

- [ ] Every workload runs on a platform whose report you read. Each waiver has
  a reason that is still true. On Docker, `rp_filter` is 1 or 2 on the host,
  or nothing there listens on UDP on all addresses.
- [ ] The workload has no route except the gateway. Nothing of yours that
  takes orders is reachable from it.
- [ ] The DNS handler looks nothing up for the workload
  ([why](../modules/network/dns/forwarding.md#never-a-resolver-for-workloads)).
- [ ] The relay listener has `WithAuthorizer`, and accepts only relay leases.
- [ ] TLS mode is set the same in the gateway and `egress`. Each tunnel
  exception is needed.
- [ ] Rules name method, path and port, not only the host. `Rules.Warnings` is
  empty or understood.
- [ ] The emergency document exists, has a short maximum age, and you have
  practised publishing it.
- [ ] Credentials are narrow, and bound to hosts that do not echo requests.
  Credential headers of your services are in `WithCredentialHeaders`.
- [ ] Every gateway process hears of revocations and calls `Disconnect` and
  `Invalidate`.
- [ ] Audit is on for the gateway, broker, approvals, identities and CA. You
  know which operations may run unrecorded, and mark the rest
  `audit.require`. You alert on lost, dead and old events.
- [ ] Databases where a lost commit matters use `synchronous=FULL`. Restores
  are planned: [sequences go back](../modules/policy/revisions/versions.md#restoring-a-backup).
- [ ] Operators are authenticated and authorized by your application.
- [ ] The limits of [what is not guaranteed](#what-is-not-guaranteed) are
  acceptable for your data.

## When something goes wrong

### A CA key leaked

1. [`Revoke`](../modules/pki/ca/rotation.md#a-leaked-key) the generation. Read
   the `StillTrustedError` if there is one.
2. If it was active, nothing is issued and inspection fails until you
   activate another: `Announce` and `Activate` for a managed domain,
   [`Request` and `Install`](../modules/pki/ca/offline-root.md) or `Adopt` for an
   external root. A retired generation cannot be revoked.
3. `Reload` every other process, and stop one that cannot. Cut the tenant's
   open flows with `CutWhere`.
4. Restart every client that trusted the old root, with the new bundle. Close
   and start workloads again. No revocation list reaches them.
5. An issuer under an external or offline root
   [needs a new root](../modules/pki/ca/offline-root.md#a-leaked-issuer). Check
   each trust domain that shares one.
6. If the sealing key or the CA store was exposed, treat every domain in it as
   leaked.

### A workload is compromised

1. Revoke its lease and `Disconnect` it on every gateway. With
   `workload/core`, `Revoke`, read the `Logs`, then `Close`.
2. Revoke its approved requests. Reject the pending ones, or revoke them as an
   administrator (`WithAdministrator`). A used-up approval cannot be revoked:
   `Disconnect` ends what it started.
3. If a destination is the problem, deny it in the emergency document.
4. Read the audit log by its identity. `gateway.allow` and `credential.use`
   say what it was allowed to do, without queries or bodies, and records that
   were not required may be missing. A `gateway.cancel`, or a `gateway.end`
   that failed, may still have taken effect upstream.
5. Undo what it did upstream. Rotate a credential if an upstream could have
   echoed it.
6. If it may have left the container, treat the engine's host as compromised.

### The policy store is unreachable

- Gateways serve their loaded rules until the maximum age, then refuse
  everything and cut open flows. One that starts during the outage refuses
  everything.
- You cannot publish a restriction to a cut-off gateway. It stops by itself,
  or you stop it.
- Do not raise the maximum age to ride it out without deciding that old rules
  are acceptable for that long.
- Afterwards, check who
  [applied what](../modules/policy/revisions/distribution.md#converged). After
  a restore, follow [restoring a backup](../modules/policy/revisions/versions.md#restoring-a-backup).

### The audit destination is unreachable

- With a buffer, events wait on local disk. Required operations whose level is
  delivered are refused. Others run. When the buffer is full, required
  operations are refused and others run unrecorded.
- Without a buffer, required operations are refused and others run unrecorded.
- Keep the buffer file. Watch `Status`. When the store is back,
  [`Flush`](../modules/auditbuffer/operations.md#when-the-destination-is-back),
  then look at dead events.
