package natsoutboxtest_test

import (
	"context"
	"errors"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/aurimasniekis/go-x/natsoutbox"
	"github.com/aurimasniekis/go-x/natsoutbox/natsoutboxtest"
)

func TestConformance(t *testing.T) {
	t.Parallel()
	natsoutboxtest.Run(t, func(*testing.T) natsoutbox.JetStream { return &natsoutboxtest.JetStream{} })
}

func TestFailures(t *testing.T) {
	t.Parallel()
	js := &natsoutboxtest.JetStream{Stream: "A"}
	msg := &nats.Msg{Subject: "a", Header: nats.Header{"Nats-Msg-Id": {"1"}}, Data: []byte("x")}
	publish := func(ctx context.Context) error {
		_, err := js.PublishMsg(ctx, msg)
		return err
	}

	js.FailNext(nats.ErrMaxPayload, nil, nats.ErrConnectionClosed)
	for i, want := range []error{nats.ErrMaxPayload, nil, nats.ErrConnectionClosed} {
		if err := publish(t.Context()); !errors.Is(err, want) {
			t.Errorf("publish %d = %v, want %v", i, err, want)
		}
	}
	js.SetError(jetstream.ErrNoStreamResponse)
	if err := publish(t.Context()); !errors.Is(err, jetstream.ErrNoStreamResponse) {
		t.Errorf("during the outage = %v", err)
	}
	js.SetError(nil)

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := publish(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("ended context = %v", err)
	}
	js.Stall(true)
	if err := publish(ctx); !errors.Is(err, context.Canceled) {
		t.Errorf("stalled = %v", err)
	}
	js.Stall(false)

	// The stored copies are not the caller's memory.
	msg.Data[0] = 'y'
	msg.Header["Nats-Msg-Id"][0] = "2"
	got := js.Messages()
	got[0].Data[0] = 'z'
	if again := js.Messages(); len(again) != 1 || string(again[0].Data) != "x" || again[0].Header.Get("Nats-Msg-Id") != "1" {
		t.Errorf("stored = %+v", again)
	}
}
