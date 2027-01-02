# egressgateway

A gateway for programs that should reach some services and not others, put
together from go-x modules: policies with revisions, approvals, credentials the
workload never sees, an explicit proxy and transparent access, a certificate
authority per tenant, workload identities, an audit log, and a second gateway
that follows the first. With `-docker` it also runs an ordinary container that
has no other way out, and with `-docker -no-network` only one that has no
network at all (scene 9 below).

Everything runs on this machine (`-docker` pulls one image): the upstream services are fakes, the names are
`*.example.com` and the API's secret is made up at every start.

## Run it

```sh
cd examples/egressgateway
export EGRESSGATEWAY_FOLLOWER_TOKEN=$(openssl rand -hex 32)   # only for scene 7
go run .
```

The page is <http://127.0.0.1:8080>, the proxy is `127.0.0.1:3128`. It needs
the IPv6 loopback address `::1`, where the fake upstreams listen. State is kept
in a temporary directory and removed on exit, and so are the `.env` files
below; a process that is killed leaves them behind. An `-out` directory that
others can write is refused.

For each workload it writes a file with what that workload is given, its lease
token included. In a second terminal, in the same directory:

```sh
. egressgateway-run/build-agent.env   # HTTPS_PROXY, CA, UPSTREAM_CA, PORT, DNS_PORT
api=https://api.example.com:$PORT
events=https://events.example.com:$PORT
```

`curl` takes the proxy from `HTTPS_PROXY`, so the token is not on a command
line, where the process list would show it. The address of the page is not in
the workload's file: a workload that has it could approve its own requests. It
is in `operator.env`, for a third terminal, the operator's:

```sh
. egressgateway-run/operator.env      # PAGE
```

The services are on `$PORT`, not on 443: nothing here needs a privileged port.

There are two workloads, `build-agent` of tenant `acme` and `report-agent` of
tenant `globex`. A program that honors no proxy variable gets a base URL
instead, a service endpoint on the gateway, and presents its lease token there
(the gateway takes it off before the request goes upstream):

```sh
printf 'Authorization: Bearer %s' "$TOKEN" | curl -H @- "$STATUS_URL/"
```

The answer is `all systems up`. A rule allows that service to the endpoint
`status` only: through the proxy it is refused. The endpoint is plain HTTP,
which is right on loopback only.

## Scene 1: allow, deny, and a credential the workload never sees

```sh
curl --cacert "$CA" $api/items
curl --cacert "$CA" -X DELETE $api/items
```

The first answers `three items (credential accepted)`: the gateway attached the
API's token, which is in no file of the workload. The second is refused with
`{"code":"denied",…}`: no rule allows it.

## Scene 2: approval

```sh
curl --cacert "$CA" -d one $api/items
```

Refused with `approval_required` and an `approval_id`. Approve it on the page,
or in the operator's terminal with
`curl -d id=apr_… -d version=1 $PAGE/approve` (the page shows the version; a
vote without the version the approver saw is refused). Send the same request
again: it
answers `item created`. A third time it waits for a new approval, and so does
another body: an approval is for one operation, once.

## Scene 3: a policy change cuts an open stream

```sh
curl -N --cacert "$CA" $events/events
```

A line arrives every second. On the page, add `disabled: true` under `id:
events` in the access document and press *Publish access*. The stream ends with
an error from curl, not as a complete answer. Publish it again without the line
to restore it. *Revoke identity* does the same to everything one workload has
open, and that workload is refused from then on (restart to get it back).

## Scene 4: why was it decided like that?

On the page, under *Explain a decision*, ask about a `POST` to
`api.example.com` on `/items`. The page shows the answer a client would get, the
layer, policy and rule that decided it, and the trace of every rule asked. The
question is written as the gateway would write it (`Decider.ConnectOperation`
and `egress.RequestOperation`), so a path it would refuse or read differently,
such as one with `..`, is an error. For `dns.resolve` the page says whether the
name is answered, and by which rules (`Decider.ExplainResolve`).

Where a tunnel is refused because a rule has to see the request, or a name is
not answered because a rule asks for what a lookup cannot do, *Blocked by*
names that rule. Rules that demand both inspection and passthrough are shown as
a *Conflict*. All of this is for operators: the refused client gets a code and a
reason, and a refused lookup gets no address, never a layer, policy or rule
name. The *Audit* table shows what happened: `gateway.allow`,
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
(`$PAGE/ca/acme.pem`, in the operator's terminal) now has two roots. Press *Activate*: new certificates
come from the new root, cross-signed by the old one, so the running client goes
on working with its old file. *Retire old* is refused until no certificate under
the old root can still be alive (a day and an hour here); by then every client
must have the new bundle.

## Scene 7: a second gateway

With the same `EGRESSGATEWAY_FOLLOWER_TOKEN` as the first, in another terminal:

```sh
go run . -follow http://127.0.0.1:8080 -page 127.0.0.1:8081 \
  -proxy 127.0.0.1:3129 -out egressgateway-run-2
```

It loads the documents over HTTP with long polling and reports what it serves.
The first page's *Convergence* table shows both gateways; *Done* is yes when
both apply the revision and neither runs anything under an older one. A gateway
that was expected and has not reported is under *Missing*: the first expects a
second one whenever it was given the token. Source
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
only restricts and wins over the access document. *Lift the emergency* ends it;
publishing empty content, or a document that restricts nothing (no enabled rule
or default beyond a plain allow), is refused, so that a field left out of a
request cannot lift it. `rules: []` with `default: {effect: deny}` is accepted
and blocks everything.

**A gateway that is cut off.** Stop the first gateway and keep the second. It
goes on with the rules it has until it has not confirmed them for their maximum
age, 15 seconds for the emergency document and 30 for access. From then on new
requests are refused. The gateway is asked to decide open streams again when
the rules would get too old, so they are cut then too. Either
document being too old refuses everything, so the emergency document's 15
seconds count for both (the gateway waits at least a second between two
decisions of a flow, and a decision takes a moment). A gateway that never
loaded its documents refuses everything.

## Scene 8: the audit store goes away

Press *Switch the store off*, then run scene 1 a few times. Requests still work:
their records are on disk in the buffer, and *Waiting in the buffer* counts
them. Switch it on: they arrive in the table shortly after. Stopping the
program while the store is off loses what waits: it tries once more to deliver
(`auditbuffer.Flush`, for at most 5 seconds), logs how many events are left and
deletes the buffer with the rest of the state. A second interrupt ends the program at once; the state directory in the
system's temporary directory then stays.

## Scene 9: a container with no other way out (`-docker`)

```sh
cd examples/egressgateway
go run . -docker          # DOCKER_HOST selects the engine: a unix:// socket
```

An ordinary image with curl and git, pinned by digest, is started through
`workload/core` on `workload/docker`. Nothing is installed in it and it gets no
proxy setting. It runs [container.sh](container.sh), and the page shows its
output, its identity (`acme/container@<lease ID>`, the actor in the *Audit*
table) and the preflight report, which is also logged:

1. A request and a `git clone` are allowed and inspected. It trusts the
   tenant's root through variables such as `CURL_CA_BUNDLE`.
2. A forbidden host is refused with the reason. (A name that no DNS rule lists
   does not resolve at all, and the client hears no reason.)
3. A connection to an address, a datagram to a DNS server of its own and DNS
   over HTTPS get nowhere.
4. A write waits: approve it on the page within a few minutes.
5. An event stream stays open: *Revoke container* cuts it. *Close container*
   removes the container and everything around it.

It needs Docker Engine 28 or newer on Linux, and the Go toolchain: the helper
binary that runs beside the container is built at start. The first run pulls
the image. Without a usable engine, or when a guarantee cannot be shown, the
program ends and says why; it never starts a weaker container. Ending it
removes what it made on the engine, the helper image included; the pulled image
stays. What a killed program left is removed at the next start with the same
`-out`.

### Without any network

```sh
go run . -docker -no-network
```

This runs one ordinary container in the same image with
`workloads.NoNetwork`, prints its output as it comes
(`Workload.FollowLogs`), removes it and exits. No gateway, page, grant or token
takes part, and no guarantee is waived. [offline.sh](offline.sh) shows that it
has no IPv4 route and reaches neither an address nor a name. It can run while
`go run . -docker` serves from the same `-out`.

On Docker, "none" is a container in network mode `none`: it has the loopback
interface and nothing else, so not even the gateway or the engine's host is
there to reach. It has limits, described in
[the guide of `workload/docker`](https://github.com/aurimasniekis/go-x/blob/main/workload/docker/docs/isolation.md):
the engine does not prevent whoever can call its API from attaching a network
later, which the platform detects and then stops the container, but until it
has stopped it can use that network. The output, the exit code and timing still
leave the container, and it shares the host's kernel. At most 64 KiB of output
is followed, and what the engine has rotated away is lost.

Limits:

- **`network.no_host` is waived**, as Docker cannot show it. Check on the
  engine's host that `net.ipv4.conf.all.rp_filter` is 1 or 2, or that nothing
  there listens on UDP on all addresses.
- The relay beside the container connects to a listener on an address of this
  machine that is not loopback (`-docker-gateway` sets it), with a rootless
  engine that of a network interface, which can be a public one; the address is
  logged at start. Others on that network can connect to it. Without the token
  of a container's lease every stream is refused, but their silent connections
  can fill the places for streams that are being opened, which all sources
  share: new connections of the container, DNS included, are then refused. Let
  your firewall admit only the engine to that port.
- Do not delete the `-out` directory while the program runs: its lock goes with
  it, and a second start then removes the first one's container.
- No memory limit is set, and a rootless engine without cgroups cannot limit
  processes either.
- A program that reads only the image's CA file, and no variable, cannot
  connect.
- The fake services are on a high port, so the container asks for it in
  `Gateway.Ports`, and the `Access` confirms it in `Grant.Ports` (`access.go`).
  Services on 443 need none of this.
- Identities are in memory, so a killed program's grants end with it. With a
  database, revoke them before `Sweep`, as the guide of `workload/core` shows.
- The integration tests run both commands on a Linux engine. macOS has not run.

## What to copy

| File | What it shows |
| ---- | ------------- |
| `access.go` | `workload.Access` over the identity store, the CA and the gateway |
| `container.go` | the relay side of the gateway, the runner, the one waiver, sweep and shutdown |
| `node.go` | the wiring and its order, each document as a `revisions.Live` with the gateway as its target, shutdown with `auditbuffer.Flush`, the gateway's network policy |
| `rules.go` | compiling the documents, the first revisions, publishing, explaining a decision or a lookup |
| `offline.go` | a container without any network, its output followed, without gateway or grant |
| `endpoints.go` | a service endpoint for a client that takes a base URL |
| `identities.go` | identity from a lease as an `identity.Name`, for the proxy and for transparent connections, and cutting what is open on revocation |
| `networks.go` | transparent listeners, the DNS server and the inspection settings the tunnel exceptions come from |
| `authority.go` | certificate authorities, sealed keys, rotation, credentials bound to hosts |
| `audit.go` | a buffer in front of a remote audit store |
| `page.go` | forms that other sites cannot submit |
| `requests.go` | waiting at shutdown for the handlers that closing an `http.Server` leaves running |

## In production

This is a demonstration on one machine. An application must do these
differently:

- **Keys.** The master key that seals the CA keys is made at start and lost at
  exit; keep it in a secret store or KMS. Upstream secrets come from a
  `credential.Provider` over your secret store, not `Static` of a random string.
- **Storage.** Databases are in a temporary directory, approvals and CA state
  with them, and identities are in memory. Keep them on disk with backups, and
  store identities in a database (`auth/sqlstore`).
- **Bounds on staleness.** A cut-off gateway goes on for the maximum age of a
  document (`live.WithMaxAge`). Choose it; a source that is not a
  `*live.Value` states its age with `egress.Aged`.
- **Rules.** Name the port as well as the host and scheme
  (`destination.port == 443`).
- **Network policy.** Remove the `::1` exception and the fake upstreams' roots
  (`netpolicy.Policy` in `node.go`); allow only the internal addresses you have
  to.
- **Limits.** Set the gateway's limits for your load: `gateway.WithMaxFlows`
  per identity, `WithMaxTotalFlows` and `WithMaxBody`.
- **TLS for the page.** The page and the policy distribution are plain HTTP on
  loopback. Serve both over TLS, and follow over `https` only: a follower
  takes what its source says.
- **Login.** There is none: whoever reaches the page is the approver `maria`
  and may publish, rotate and revoke. Authenticate people (see the
  `authwebapp` example), take the actor from the session, authorize each
  action, and keep the page where workloads cannot reach it. Decide in
  particular who may publish the emergency document and who may lift it.
- **Workloads.** Without `-docker` nothing isolates them: a local process can
  skip the gateway, read another workload's file or call the page. Isolate each
  one (scene 9) so the gateway is its only route, hand it its enrollment token, and let it
  enroll and renew itself.
- **Transparent identity.** A workload is told apart by the listener it
  reaches, which is as good as the network that keeps others from it.
  `network/relay` sends a token with every connection.
- **More than one machine.** Give every gateway its own follower credential and
  ID, and compare convergence with the list of gateways you expect
  (`Convergence.Missing`). Alert on followers that are silent or missing.
  Approvals and which flows spent one are per process.
  CA state must be shared, with `ca.WithMinAnnounce` longer than it takes every
  process and client to get the new bundle.
- **Audit.** The buffer is for a store on another machine. With a local one,
  `auditchain` alone is the record. Watch `Lost`, `Dead` and the age of the
  oldest waiting event, and decide which operations need
  `auditbuffer.Delivered`. At shutdown, keep the buffer on disk so that what
  waits is delivered at the next start, and give `Flush` enough time.
- **Retention and restore.** Decide how long audit events, approvals and
  revisions are kept. After restoring the policy database from a backup,
  sequences go back: see `MinSequence` in `policy/revisions`.
- **Ports.** Listen on 80 and 443 for transparent access, and use
  `dns.Arrival` on port 53.

## Limits

- An approval covers the method, URL, body and credential, not the headers.
- A tunnel shows the host, port and byte counts, and can carry anything.
- The query string of a request is shown to approvers on the page, as part of
  the URL they approve. Do not send secrets in it.
- The explanation is of the rules this gateway has now, and of a first decision:
  it says `approval_required` also where an approval waits to be used, and it
  reads no body.
- Stopping the program cuts the page's connections and waits at most 5 seconds
  for the requests that still run. One that runs longer is logged and left
  behind, and the state it uses is removed.
- Bytes already sent stay sent: a cut request may have taken effect upstream.
- The end of a request is recorded as `gateway.cancel` (`client_gone`), not
  `gateway.end`, when the client hangs up before the gateway is done with it,
  which can happen although it got the whole response. Read both when you look
  for how a request ended; its start is recorded as `gateway.allow`.

## What is tested

| Guarantee | Test |
| --------- | ---- |
| What no rule allows is refused, and the API's secret is nowhere a workload or a log reader looks | `TestAllowDenyAndCredential`, `TestSecretsAreNotShown` |
| The credential goes to its host over TLS only | `TestCredentialAndRulesAreBound` |
| An approval is for one operation, once, in the version the approver saw | `TestApprovalRunsOnce`, `TestApprovalVersionAndReject` |
| A published change or a revoked identity cuts open streams | `TestPolicyChangeCutsStream`, `TestEmergencyRevocation`, `TestRevokedIdentityLosesItsStream` |
| Rules that cannot be confirmed end open streams and refuse new requests | `TestStreamEndsWhenTheRulesCannotBeConfirmed`, `TestFollowerWithoutItsSourceRefuses` |
| Only the exception can be tunneled | `TestPassthroughException`, `TestOnlyOneHostCanBeTunneled` |
| Why a tunnel is refused, why a name is not answered and that rules conflict are shown to the operator; the client learns no rule or policy name | `TestRefusedTunnelIsExplainedToTheOperatorOnly`, `TestLookupIsExplainedToTheOperatorOnly`, `TestConflictingRulesAreExplainedToTheOperatorOnly` |
| The endpoint needs a lease token, which does not go upstream; its service is refused through the proxy | `TestServiceEndpoint` |
| A workload cannot reach the page through the gateway | `TestWorkloadCannotReachThePage`, `TestWorkloadCannotReachThePageByName` |
| Only *Lift* ends an emergency | `TestOnlyLiftLiftsTheEmergency` |
| A container gets a lease bound to tenant, ID and generation; revoking it, by grant or by workload, cuts its open streams; unknown policies are refused | `TestAccess`, `TestRevokeThenDisconnect` |
| The relay listener takes only the tokens of containers' leases, and names are answered for the token that asks | `TestForeignLeaseAtTheRelay`, `TestDNSOfTheRelays` |
| A refused platform or a missing engine starts nothing | `TestRefusedContainerIsNotStarted`, `TestNoUsableEngine` |
| A container without a network is asked for without ports, DNS, token or waiver, its output is there while it runs, and it is removed after an exit, a failure or an interrupt | `TestOfflineContainer`, `TestOfflineContainerThatFailsOrIsInterrupted` |
| A platform that cannot run one is not asked for a container with a gateway instead | `TestOfflineNeedsAPlatformThatCan` |
| On a real engine, that container has no IPv4 route, reaches neither an address nor a name, and its output arrives while it runs | `TestIntegrationContainer/without_a_network` |
| The grant confirms only the extra gateway ports that the gateway serves, and the relay of the container gets that port | `TestAccess`, `TestPortsAndWaivers` |
| On a real engine: scene 9, and nothing is left after closing or after a crash (`go test -tags integration -run '^TestIntegration' .`) | `TestIntegrationContainer`, `TestIntegrationLeftovers` |
| A change that cannot be recorded does not happen, and events wait out an absent audit store | `TestNothingChangesUnrecorded`, `TestAuditStoreOffAndOnLosesNothing` |
| Shutdown waits for page requests that still run, but not for one that does not end | `TestCloseWaitsForPageRequests`, `TestCloseDoesNotWaitForever` |
| Shutdown delivers what it records itself; a store that fails or does not answer does not hold it past its limit, and what is left is logged | `TestCloseDeliversTheLastEvents`, `TestCloseSaysWhatItCouldNotDeliver`, `TestCloseStopsAtItsLimit` |

## Tests

`go test ./...` runs every scene on loopback with random ports:
`step1_test.go` (scenes 1 to 4 and that secrets are nowhere to be read),
`step2_test.go` (5 and 6), `step3_test.go` (7 and 8), `page_test.go`,
`explain_test.go`, `offline_test.go` and `close_test.go`. The
`guarantees*_test.go` files hold the promises that the scenes do not show. Without `::1` they are skipped, except
in CI (`CI` set), where they fail.
