# pubsub

[![Go Reference](https://pkg.go.dev/badge/github.com/aurimasniekis/go-x/pubsub.svg)](https://pkg.go.dev/github.com/aurimasniekis/go-x/pubsub)

In-process publish/subscribe bus with bounded subscriber queues that drop instead of blocking.

## Install

```sh
go get github.com/aurimasniekis/go-x/pubsub@latest
```

## Usage

```go
bus := pubsub.New[string]()
sub := bus.Subscribe(8, "jobs") // no topics: every topic
defer sub.Close()

bus.Publish("jobs", "build") // never blocks; a full queue drops and counts
fmt.Println(<-sub.C(), sub.Dropped())
```

`Publish` never blocks: a subscriber with a full queue loses the event and
`Sub.Dropped` counts it. The bus lowers latency and is never the durable
mechanism. `Bus` and `Sub` are safe for concurrent use.

## Guides

- [Lossy delivery](docs/lossy-delivery.md): drops, queue sizing, pairing with a durable store.

## Stability

This module is pre-1.0: minor releases may change the API, and every change
is listed in the [changelog](CHANGELOG.md).
