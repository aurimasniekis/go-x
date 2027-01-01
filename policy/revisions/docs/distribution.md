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
just started holds the zero head and takes what it gets.

To use it with `policy/live`, write the loader as in
[following the active version](following.md), with `load(ctx, known)` where
that one calls `store.Load(ctx, name, known)`, and `revisions.ErrUnchanged`
handled the same way.

## Long polling

With `WithWait`, the server holds a request that has nothing new until there
is something, or the wait ends. It looks again when `Store.Wake` is called,
and every `WithRecheckInterval` (1 second by default) whether or not it was.
`Store.Activate` calls `Wake` itself. Call it after your transaction commits
when you use `ActivateTx`.

A wake-up is only a hint. When the handler's process hears nothing, for example
because another process activated, a waiting request is answered at the next
recheck. A follower that is not waiting sees the change at its next poll.

Keep these longer than the wait: the timeout of your `http.Client`, of proxies
on the way, the server's `WriteTimeout` and the context of the load. For
`policy/live` that context is its load timeout (10 seconds by default). It
counts the age of a value from the start of the load that confirmed it, so the
wait also makes a value that much older: keep the wait well below the maximum
age. A `GetFresh` on such a value can take as long as the wait.

The server holds at most `WithMaxWaiting` requests (1024) and answers the rest
at once. It shares the places among nobody: one caller can take them all, which
costs the others only the early answer.

## Report

After each change of what a process serves, and on a timer well below its
maximum age, report it:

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

Before anything was applied, leave `Sequence` 0 and `Digest` empty. The store
sets `ConfirmedAt` from its own clock, and the server sets the `ID`: a report
that names another one is refused.

## Converged

```go
head, err := store.Activate(ctx, activation, validate)
// ...
c, err := store.Converged(ctx, "rules", head.Sequence)
```

| List | Followers that |
| --- | --- |
| `Applied` | reported within their maximum age, serve at least that sequence and have no pending work |
| `Behind` | reported within their maximum age and are not applied |
| `Silent` | were not heard of for longer than their maximum age |
| `Diverged` | hold something the store does not; each is also in `Behind` or `Silent` |

`c.Done()` is true when `Behind` is empty. Read what that does not say:

- A follower that never reported, or was forgotten, is in no list. `Done` is
  true for a name nobody reported about. Compare with your own list of the
  processes that should be there.
- A silent follower refuses by now **if it is healthy**: the age is checked by
  its own code and clock. The work it last reported as pending may still run.
- Reports are the follower's own word. Authentication stops one from speaking
  for another, not from being wrong about itself, and a very small `MaxAge`
  makes it silent soon.
- Ask about the current sequence. See below.

`Forget(ctx, name, id)` removes a process that is gone for good.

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
- Long polls keep `http.Server.Shutdown` waiting for up to the maximum wait.
- The table of reports is not part of `Schema`: install it with
  `InstallFollowers`, or put `FollowersSchema` in a migration and check it with
  `VerifyFollowers`.
