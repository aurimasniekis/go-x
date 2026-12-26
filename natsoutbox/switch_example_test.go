package natsoutbox_test

import (
	"context"
	"errors"
	"fmt"

	"github.com/aurimasniekis/go-x/natsoutbox"
	"github.com/aurimasniekis/go-x/natsoutbox/natsoutboxtest"
	"github.com/aurimasniekis/go-x/outbox"
	"github.com/aurimasniekis/go-x/redact"
)

// busSettings is what an application keeps about its event bus.
type busSettings struct {
	URL   string
	Creds []byte
}

// Follow the settings of an application. The dial function here stands in for
// Connect, so that no server is needed.
func ExampleSwitch() {
	sw, err := natsoutbox.NewSwitch(func(_ context.Context, s busSettings) (natsoutbox.Conn, error) {
		if s.URL == "" {
			return nil, errors.New("no URL")
		}
		return natsoutbox.New(&natsoutboxtest.JetStream{})
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer sw.Close()

	ctx := context.Background()
	m := outbox.Message{ID: "evt_1", Subject: "orders.created"}
	fmt.Println(sw.Status().State, "-", sw.Publish(ctx, m))

	// Call Apply after the settings are saved.
	if err := sw.Apply(ctx, busSettings{URL: "tls://nats.example.com:4222"}); err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(sw.Status().State, "-", sw.Publish(ctx, m))

	// Settings that do not work leave the connection as it was.
	fmt.Println(sw.Apply(ctx, busSettings{}))
	fmt.Println(sw.Status().State, "-", sw.Status().LastError)

	sw.Disable()
	fmt.Println(sw.Status().State)
	// Output:
	// disabled - natsoutbox: not connected
	// connected - <nil>
	// natsoutbox: apply: no URL
	// connected - no URL
	// disabled
}

// Connect a switch to a real server. It needs one, so it is compiled but not
// run.
func ExampleNewSwitch() { //nolint:testableexamples // needs a NATS server
	sw, err := natsoutbox.NewSwitch(func(ctx context.Context, s busSettings) (natsoutbox.Conn, error) {
		p, err := natsoutbox.Connect(ctx, s.URL, natsoutbox.WithCreds(s.Creds), natsoutbox.WithStream("EVENTS"))
		if err != nil {
			return nil, err // not p: a nil *Publisher is not a nil Conn
		}
		return p, nil
	})
	if err != nil {
		fmt.Println(err)
		return
	}
	defer sw.Close()
	if err := sw.Apply(context.Background(), busSettings{URL: "tls://nats.example.com:4222"}); err != nil {
		fmt.Println(err)
	}
}

// Ask a publisher whether its connection is up.
func ExamplePublisher_Connected() {
	p, err := natsoutbox.New(&natsoutboxtest.JetStream{})
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(p.Connected()) // the fake has no connection to lose
	// Output: true
}

// Connect with credentials that are not in a file, such as ones read from a
// database. It needs a server, so it is compiled but not run.
func ExampleWithCreds() { //nolint:testableexamples // needs a NATS server
	var creds []byte // the contents of a NATS credentials file
	p, err := natsoutbox.Connect(context.Background(), "tls://nats.example.com:4222", natsoutbox.WithCreds(creds))
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(p.Connected())
	p.Close()
}

// Remove the application's own secrets from error texts.
func ExampleWithRedactor() {
	r := redact.New()
	r.Add("correct-horse")
	sw, err := natsoutbox.NewSwitch(func(context.Context, busSettings) (natsoutbox.Conn, error) {
		return nil, errors.New("nats://app:pw@nats.example.com refused correct-horse")
	}, natsoutbox.WithRedactor(r))
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(sw.Apply(context.Background(), busSettings{}))
	// Output: natsoutbox: apply: nats://nats.example.com refused [REDACTED]
}
