# egressgateway

A gateway for programs that should reach some services and not others, put
together from go-x modules: policies with revisions, approvals, credentials the
workload never sees, an explicit proxy and transparent access, a certificate
authority per tenant, workload identities, an audit log, and a second gateway
that follows the first.

Everything runs on this machine: the upstream services are fakes, the names are
`*.example.com` and the API's secret is made up at every start.

## Run it

```sh
cd examples/egressgateway
export EGRESSGATEWAY_FOLLOWER_TOKEN=$(openssl rand -hex 32)   # only for scene 7
go run .
```

The page is <http://127.0.0.1:8080>, the proxy is `127.0.0.1:3128`. It needs
the IPv6 loopback address `::1`, where the fake upstreams listen. State is kept
in a temporary directory and removed on exit; the files for the workloads (next
paragraph) stay, with lease tokens that are worth nothing after it.

For each workload it writes a file with what that workload is given. In a
second terminal, in the same directory:

```sh
. egressgateway-run/build-agent.env   # PROXY, CA, UPSTREAM_CA, PORT, DNS_PORT, PAGE
api=https://api.example.com:$PORT
events=https://events.example.com:$PORT
```

The services are on `$PORT`, not on 443: nothing here needs a privileged port.

There are two workloads, `build-agent` of tenant `acme` and `report-agent` of
tenant `globex`.

## Scene 1: allow, deny, and a credential the workload never sees

```sh
curl -x "$PROXY" --cacert "$CA" $api/items
curl -x "$PROXY" --cacert "$CA" -X DELETE $api/items
```

The first answers `three items (credential accepted)`: the gateway attached the
API's token, which is in no file of the workload. The second is refused with
`{"code":"denied",…}`: no rule allows it.

## Scene 2: approval

```sh
curl -x "$PROXY" --cacert "$CA" -d one $api/items
```

Refused with `approval_required` and an `approval_id`. Approve it on the page,
or with `curl -d id=apr_… $PAGE/approve`. Send the same request again: it
answers `item created`. A third time it waits for a new approval, and so does
another body: an approval is for one operation, once.

## Scene 3: a policy change cuts an open stream

```sh
curl -N -x "$PROXY" --cacert "$CA" $events/events
```

A line arrives every second. On the page, add `disabled: true` under `id:
events` in the access document and press *Publish access*. The stream ends with
an error from curl, not as a complete answer. Publish it again without the line
to restore it. *Revoke identity* does the same to everything one workload has
open, and that workload is refused from then on (restart to get it back).

## Scene 4: why was it decided like that?

On the page, under *Explain a decision*, ask about a `POST` to
`api.example.com` on `/items`. The trace lists every layer and rule with
whether it matched. The *Audit* table shows what happened: `gateway.allow`,
`credential.use`, `approval.decide`, `gateway.deny`, `gateway.cancel`.

## Scene 5: transparent access, DNS and one exception

Here the client knows of no proxy. It asks the workload's DNS server for the
name and connects to the answer.

```sh
dig +short -p $DNS_PORT @127.0.0.1 api.example.com        # 127.0.0.1: the gateway
dig +short -p $DNS_PORT @127.0.0.1 elsewhere.example.com  # nothing: no rule names it
curl --noproxy '*' --cacert "$CA" --resolve api.example.com:$PORT:127.0.0.1 $api/items
curl --noproxy '*' --cacert "$UPSTREAM_CA" --resolve pinned.example.com:$PORT:127.0.0.1 \
  https://pinned.example.com:$PORT/
```

(`--resolve` stands for the workload's resolver being set to that DNS server.)

The API is inspected: curl needs the tenant's root, and rules, credential and
audit apply as through the proxy. `pinned.example.com` is the one exception: it
is tunneled, so curl verifies the service's own certificate, and the gateway
sees the host and port only. Each tenant has its own root: source
`report-agent.env` and use `acme-ca.pem` with its port, and curl refuses the
certificate.

## Scene 6: root rotation while a client runs

Leave a client running with the trust file it has:

```sh
while sleep 2; do
  curl -sS --noproxy '*' --cacert "$CA" --resolve api.example.com:$PORT:127.0.0.1 $api/items
done
```

On the page press *Announce root* for `acme`: the bundle
(`$PAGE/ca/acme.pem`) now has two roots. Press *Activate*: new certificates
come from the new root, cross-signed by the old one, so the running client goes
on working with its old file. *Retire old* is refused until no certificate under
the old root can still be alive (a day and an hour here); by then every client
must have the new bundle.

## Scene 7: a second gateway

With the same `EGRESSGATEWAY_FOLLOWER_TOKEN` as the first, in a third terminal:

```sh
go run . -follow http://127.0.0.1:8080 -page 127.0.0.1:8081 \
  -proxy 127.0.0.1:3129 -out egressgateway-run-2
```

It loads the documents over HTTP with long polling and reports what it serves.
The first page's *Convergence* table shows both gateways; *Done* is yes when
neither runs anything under an older revision. Source
`egressgateway-run-2/build-agent.env` and repeat scene 1 against it. It has its
own identities, certificate authorities, credentials and audit log, and no
approvals: a write is refused there with `approval_unavailable`.

**Emergency revocation.** Keep a stream open through each gateway (scene 3),
then publish this as the emergency document:

```yaml
apiVersion: policy/v1
id: incident
rules:
  - id: stop-events
    when: destination.host == "events.example.com"
    result: {effect: deny, reason: stopped during an incident}
```

Both streams are cut and the table returns to *Done*. The emergency document
only restricts and wins over the access document. Publish an empty one to lift
it. It has the shorter maximum age, 15 seconds against 30 (`node.go`): how long
a gateway goes on with rules it cannot confirm. One that never loaded its
documents refuses everything.

## Scene 8: the audit store goes away

Press *Switch the store off*, then run scene 1 a few times. Requests still work:
their records are on disk in the buffer, and *Waiting in the buffer* counts
them. Switch it on: they arrive in the table shortly after, none lost.

## What to copy

| File | What it shows |
| ---- | ------------- |
| `node.go` | the wiring and its order, shutdown, the gateway's network policy |
| `rules.go` | revisions into live values, `Invalidate` before a revision counts as applied, publishing, explaining |
| `identities.go` | identity from a lease, for the proxy and for transparent connections |
| `networks.go` | transparent listeners and the DNS server |
| `authority.go` | certificate authorities, sealed keys, rotation, credentials bound to hosts |
| `audit.go` | a buffer in front of a remote audit store |
| `page.go` | forms that other sites cannot submit |

## In production

This is a demonstration on one machine. An application must do these
differently:

- **Keys.** The master key that seals the CA keys is made at start and lost at
  exit; keep it in a secret store or KMS. Upstream secrets come from a
  `credential.Provider` over your secret store, not `Static` of a random string.
- **Storage.** Databases are in a temporary directory, approvals and CA state
  with them, and identities are in memory. Keep them on disk with backups, and
  store identities in a database (`auth/sqlstore`).
- **TLS for the page.** The page and the policy distribution are plain HTTP on
  loopback. Serve both over TLS, and follow over `https` only: a follower
  takes what its source says.
- **Login.** There is none: whoever reaches the page is the approver `maria`
  and may publish, rotate and revoke. Authenticate people (see the
  `authwebapp` example), take the actor from the session, authorize each
  action, and keep the page where workloads cannot reach it.
- **Workloads.** Nothing isolates them here: a local process can skip the
  gateway, read another workload's file or call the page. Isolate each one so
  the gateway is its only route, hand it its enrollment token, and let it
  enroll and renew itself.
- **Transparent identity.** A workload is told apart by the listener it
  reaches, which is as good as the network that keeps others from it.
  `network/relay` sends a token with every connection.
- **More than one machine.** Give every gateway its own follower credential and
  ID, and compare convergence with the list of gateways you expect
  (`Convergence.Missing`). Approvals and which flows spent one are per process.
  CA state must be shared, with `ca.WithMinAnnounce` longer than it takes every
  process and client to get the new bundle.
- **Audit.** The buffer is for a store on another machine. With a local one,
  `auditchain` alone is the record. Watch `Lost`, `Dead` and the age of the
  oldest waiting event, and decide which operations need
  `auditbuffer.Delivered`.
- **Ports.** Listen on 80 and 443 for transparent access, and use
  `dns.Arrival` on port 53.

## Limits

- An approval covers the method, URL, body and credential, not the headers.
- A tunnel shows the host, port and byte counts, and can carry anything.
- Bytes already sent stay sent: a cut request may have taken effect upstream.
- The explanation is a second evaluation of the same documents for people to
  read. What runs is what the `Decider` said.

## Tests

`go test ./...` runs every scene on loopback with random ports:
`step1_test.go` (scenes 1 to 4 and that secrets are nowhere to be read),
`step2_test.go` (5 and 6), `step3_test.go` (7 and 8) and `page_test.go`.
