---
title: Testing with jevtest
weight: 30
summary: "A fake Jev server for tests: uniform default answers, scripted replies, call recording and a conformance suite."
---

`jevtest.NewServer(t)` starts a loopback server that speaks the wire protocol
and closes itself with the test. Point a client at it:

```go
s := jevtest.NewServer(t)
c, _ := jev.New(jevtest.APIKey, jev.WithBaseURL(s.URL))
```

Without a script it answers every question uniformly (Noul 0.5, every option
or level equally likely), which is enough for plumbing tests. To test
decisions, queue replies, or compute them from the request:

```go
s.Enqueue(jevtest.OK("jev-test", 120, 12, map[string]jevtest.Answer{
    "team": jevtest.Choice("billing", 0.9, map[string]float64{"billing": 0.95, "support": 0.05}),
}))
s.Enqueue(jevtest.Fail(429, "slow down")) // errors: Fail, Invalid, or a Reply with Header and Status

s.Handle(func(call jevtest.Call) jevtest.Reply { /* inspect call.State, call.Questions */ })
```

`s.Calls()` returns the requests received, with the model, state, questions and
headers, so a test can assert on what was sent. A `Reply{Hang: true}` stalls the
call until the client gives up, to test timeouts.

Retries wait on the client's clock: pass `jev.WithClock` a fake (for example
`clock.Fake`) to avoid sleeping in tests.

`jevtest.Run(t, newClient)` is a conformance suite for a client setup you
wrap or reconfigure; it checks typed answers, request encoding and error
classification against the fake.
