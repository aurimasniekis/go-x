---
title: TLS inspection
weight: 2
summary: "Levels of inspection settings, what each gateway mode does, and when a tunnel is possible."
---

Inspection is the default: nothing is tunneled unless somebody asks for it by
name, as a configured exception, a selective or passthrough mode, or a
`tls.mode` demand.

## Set the mode twice

Give `WithTLSMode` the same value as `gateway.WithTLSMode`. The gateway's mode
is the floor; the Decider needs to know it to answer for rules that demand
nothing.

Nothing checks that the two agree. With `passthrough` on the Decider and
`selective` on the gateway, destinations that no rule asks about are tunneled.
The opposite mismatch refuses them.

## Levels

Any rule can carry `tls.mode`. For the settings of a level, such as a tenant or
a project,
[InspectionPolicy](https://pkg.go.dev/github.com/aurimasniekis/go-x/network/egress#InspectionPolicy)
writes the guard policy:

```go
tenant, err := egress.InspectionPolicy("tenant-acme", egress.InspectionSettings{
    Mode:       egress.InspectionRequired,
    Exceptions: []egress.Exception{{Host: "pinned.example.com", Port: 443}},
})
```

| Mode of a level | Demands |
| --------------- | ------- |
| `required` | inspect, for every destination but the exceptions |
| `selective` | nothing |
| `disabled` | passthrough |

An exception only leaves the destination to the other layers. A tunnel still
needs a grant that asks for it. Policy IDs must be unique across the whole set.

Two different demands give no decision, so a level below cannot turn off what
a level above demands.

## What happens

By the gateway's mode, and what the layers demand together:

| Gateway mode | nothing | inspect | passthrough | both |
| ------------ | ------- | ------- | ----------- | ---- |
| `required`, no exception | inspect | inspect | refuse | refuse |
| `required`, configured exception | inspect | inspect | tunnel | refuse |
| `selective` | inspect | inspect | tunnel | refuse |
| `passthrough` | tunnel | refuse | tunnel | refuse |
| `disabled` | refuse | refuse | tunnel | refuse |

One case of "both" is not refused: where the gateway will inspect anyway
(`required`, no exception), a passthrough demand of a grant layer against an
inspect demand of the emergency document is inspected.

## When a connection is decided

A connection that will be inspected asks the guard layers, before a certificate
is issued: a deny stops it there. Grants are judged on each request, since they
may need a method or a path.

Of what a rule says about `network.connect` on an inspected connection, only a
deny and `audit.require` count. An approval, a credential or a body limit on it
does nothing there: put those on `http.request`.
[Rules.Warnings](https://pkg.go.dev/github.com/aurimasniekis/go-x/network/egress#Rules.Warnings)
names the rules that do so.

A tunnel is decided once, on the host and port, so it needs more:

- every layer allows `network.connect` without an approval, a credential or a
  body limit, and
- nothing about this destination needs the request. The rules are evaluated
  once more as `http.request` without `request`. The tunnel is refused if a rule
  fails, which is what reading the method or path does; or if a rule that
  applies denies, needs an approval or carries any obligation other than
  `tls.mode: passthrough`. Each enabled grant policy is evaluated on its own
  here, so the order of policies and layers does not matter, and a denial in
  one does not hide what another asks.

Write the host test before the request test. A rule that reads the request
before it tests the host refuses every tunnel, not only those of its host.

A default of a grant policy does not count as a rule about the destination. A
default deny of a guard policy does.

Where the connection could be tunneled, a grant that fails on
`network.connect` refuses the connection.
