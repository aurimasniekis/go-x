---
title: Distributing versions and convergence
weight: 30
summary: "Serve the active version over HTTP, follow it from other processes with long polling, and see who applied it."
---

One process has the database. Others follow it over HTTP and say what they
serve, so that after an activation you can ask who still acts on the old one.

## Serve

```go
if err := revisions.InstallFollowers(ctx, db); err != nil {
    return err
}
mux.Handle("/revisions", revisions.Handler(store, authorize))
```

`authorize` runs on every request and decides two things: who the caller is,
and whether it may do this. `r.PathValue("name")` is the document, `r.Method`
is `GET` to read it and `POST` to report about it. The handler takes no other
name, and refuses a repeated query parameter, so check that one.

```go
func authorize(r *http.Request) (string, error) {
    id, err := identify(r) // a client certificate, a token, ...
    if err != nil {
        return "", err
    }
    if !mayFollow(id, r.PathValue("name")) {
        return "", errors.New("not a document of this follower")
    }
    return id, nil // the follower ID that reports are stored under
}
```

The ID is stored, so it has the form of a name: 1 to 128 ASCII letters,
digits, `.`, `_`, `/`, `:` and `-`, starting with a letter or digit. Give
every process its own: two that share one overwrite each other's reports. An
error refuses the request with status 403, and its text is not sent.

The handler serves documents as they are stored and adds no encryption. Use
TLS.

## Follow

`Client.Loader(name)` takes the [`Head`](../store.go) you hold and returns the
revision and head, as `Store.Load` does. The revision has no `Author` or
`Note`, and its content matches its digest.

```go
client, err := revisions.NewClient("https://config.example.com/revisions", httpClient,
    revisions.WithWait(5*time.Second))
if err != nil {
    return err
}
load := client.Loader("rules")
r, head, err := load(ctx, held) // held: the zero Head at first
```

| Answer | Meaning |
| --- | --- |
| success | a document newer than yours |
| `ErrUnchanged` | yours is still the active one |
| `ErrRegressed` | the server went back: a lower sequence, another document under yours, or nothing active |
| `ErrNotActive` | nothing has been activated |
| anything else | not confirmed: your copy is as old as it was |

A follower that holds a head is never handed an older document. One that has
just started holds the zero head and takes what it gets. A process that
remembers the sequence `n` across restarts can ask for at least that: with
`revisions.Head{Sequence: n - 1}` as `held`, a load returns a document only
with sequence `n` or above, and `ErrRegressed` while the server has less. That
does not tell one document at `n` from another.

The client refuses a sequence that no store can have. A follower that was given
a wrong, high one by a faulty server refuses the honest server from then on;
restart it.

To keep one document loaded, pass the `Client` to
[`revisions.NewLive`](following.md#with-policylive): it loads with
`policy/live`, tells your program about a new revision and only then reports it.
Write a `policy/live` loader by hand only for what that does not cover, such as a
value made of several documents: as in
[your own loader](following.md#your-own-loader), with `load(ctx, known)` where
that one calls `store.Load(ctx, name, known)`.

## Long polling

With `WithWait`, the server holds a request that has nothing new until there
is something, or the wait ends. It looks again when `Store.Wake` is called,
and every `WithRecheckInterval` (1 second by default) whether or not it was.
After a wait it asks `authorize` again before it answers, "unchanged"
included.
`Store.Activate` calls `Wake` itself. Call it after your transaction commits
when you use `ActivateTx`.

A wake-up is only a hint. When the handler's process hears nothing, for example
because another process activated, a waiting request is answered at the next
recheck. A follower that is not waiting sees the change at its next poll.

Keep these longer than the wait: the timeout of your `http.Client`, of proxies
on the way, the server's `WriteTimeout` and the context of the load. For
`policy/live` that context is its load timeout (10 seconds by default). It
counts the age of a value from the start of the load that confirmed it, so the
wait also makes a value that much older: twice the wait plus the load interval
must stay below the maximum age. `NewLive` sets the load timeout and checks
what it can of that rule: see [following](following.md#with-policylive). A
`GetFresh` on such a value can take as long as the wait.

The server holds at most `WithMaxWaiting` requests (1024) and answers the rest
at once. It shares the places among nobody: one caller can take them all, which
costs the others only the early answer.

## Report

A [`Live`](following.md) does this for one document: with a `Store` or a
`Client` as its source, it reports at once, after each revision it applied, when
the pending work reaches or leaves 0, when its error changes, and at
`WithReportInterval` (a quarter of the maximum age). It retries a failed report
with backoff. The process with the database reports too, under the ID of
`WithFollowerID`.

Without it: after each change of what a process serves, and on a timer well below
its maximum age, report it:

```go
status := value.Status() // of a policy/live value
err := client.Report(ctx, revisions.Follower{
    Name:     "rules",
    Sequence: head.Sequence, // the newest head applied
    Digest:   head.Digest,
    Pending:  openStreamsUnderOlderRules(),
    MaxAge:   time.Minute, // how long it serves without confirmation
    Error:    errorText(status.LastError), // "" for nil; no secrets
})
```

`MaxAge` has to be true: it counts from the start of the load that confirmed
the revision. `Error` is stored with control characters replaced by spaces, and
is still the follower's text: escape it for where you show it.

Before anything was applied, leave `Sequence` 0 and `Digest` empty. The store
sets `ConfirmedAt` from its own clock, and the server sets the `ID`: a report
that names another one is refused.

## Converged

```go
head, err := store.Activate(ctx, activation, validate)
// ...
c, err := store.Converged(ctx, "rules", head.Sequence)
```

The sequence is one that was activated: 0, and a sequence above the stored one,
are errors wrapping `ErrInvalidOption`. So a misspelled name is an error, and
so is asking a restored database about a sequence it does not have.

Every known follower is in one of the first three lists:

| List | Followers that |
| --- | --- |
| `Applied` | reported within their maximum age, serve at least that sequence and have no pending work |
| `Behind` | are neither applied nor silent |
| `Silent` | have both their last report and the activation of the current head more than their maximum age ago |
| `Diverged` | hold something the store does not; each is also in `Behind` or `Silent` |

A follower is not silent right after an activation, however long it has not
reported: it may have loaded, and so confirmed the old revision, after its last
report, and it serves that for a maximum age from there.

### Done

`c.Done()` says that no known follower still acts on anything older. It is true
only when

- at least one follower is known,
- every known follower, silent ones included, last reported at least the
  sequence with no pending work, and is not diverged, and
- the name has fewer followers than `WithMaxFollowers` (`c.LimitReached` is
  false).

A silent follower that had not applied the sequence, or had work pending, keeps
`Done` false until it reports again or you remove it with
`Forget(ctx, name, id)`. Forget a process only when you know that it is gone:
one that still runs is back with its next report, and until then nothing counts
it. Process names that change at every start leave rows behind, which count
towards the limit until they are forgotten.

What `Done` does not know:

- It rests on what followers report. Authentication stops one from speaking for
  another, not from being wrong about itself.
- A process that never reported, or was forgotten, is in no list.
  `c.Missing(ids...)` returns those of your expected follower IDs that are in
  none. A report refused with `ErrFollowerLimit` because its ID already
  reports for too many names leaves the process out too.
- Ask about the current sequence. See below.

### Expired

`c.Expired()` is weaker: every follower that has not confirmed the sequence is
silent, so that a healthy one refuses by now. It is false in the cases where
there is no evidence, as `Done` is: no known follower, or the limit reached.
It does not cover:

- work that is still open, such as a stream started before the follower went
  quiet,
- a follower that is not healthy: its age is checked by its own code and clock,
- a step of the store's clock forward, which makes followers silent too early,
- a long activation transaction. `ActivateTx` takes the activation time before
  the commit, so a follower can confirm the old revision after it. Keep the
  transaction short, or wait longer by as long as it may take.

## Emergency revocation

To take something away from running processes, and know when it is gone:

1. Activate the version without it. Keep the returned head.
2. Ask `Converged` about its sequence until both hold:

   ```go
   c, err := store.Converged(ctx, "rules", head.Sequence)
   if err != nil {
       return err
   }
   gone := c.Done() && len(c.Missing(expected...)) == 0 // expected: your list
   ```

3. While that is false, look at who it is: `c.Behind`, `c.Silent`,
   `c.Diverged` and `c.Missing(expected...)`.
4. A process that is dead, or that you stop for this, cannot act any more:
   `Forget` it and take it out of `expected`.
5. For one that you cannot reach or stop, `c.Expired()` says that, if it is
   healthy, it refuses new work by now. Work that it had already started may
   still run. `Expired` says nothing about a process in `Missing`.

## After a restored backup

The database then holds lower sequences than followers have seen. A follower
that kept running gets `ErrRegressed`; report it in `Error`, with the sequence
it still holds, and it shows under `Diverged` and `Behind`. Activate the
version you want with a sequence above every one used before, as in
[restoring a backup](versions.md).

`Converged` compares only with the head of now. Once the store has passed the
sequence of a follower that holds a document from before the restore, nothing
tells them apart until it loads again.

## Limits

- A name keeps at most `WithMaxFollowers` followers (1000), and an ID reports
  for at most `WithMaxFollowedNames` names (100). Rows stay until `Forget`.
- `Error` is at most 1024 bytes; `Client.Report` cuts it. `MaxAge` is at most
  24 hours.
- The client takes documents up to 1 MiB unless `WithMaxDocumentSize` says
  otherwise. A longer one is `ErrTooLarge`.
- Neither side limits the rate of requests.
- The server answers with `Cache-Control: no-store`. A proxy that ignores it
  could repeat an old "unchanged" and so keep confirming an old revision.
- Long polls keep `http.Server.Shutdown` waiting for up to the maximum wait.
- The table of reports is not part of `Schema`: install it with
  `InstallFollowers`, or put `FollowersSchema` in a migration and check it with
  `VerifyFollowers`.
