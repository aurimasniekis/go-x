//go:build integration

package natsoutbox_test

import (
	"context"
	"crypto/rand"
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/aurimasniekis/go-x/natsoutbox"
	"github.com/aurimasniekis/go-x/natsoutbox/natsoutboxtest"
)

// The integration test runs against a NATS server with JetStream enabled,
// given by GOX_NATS_URL (and GOX_NATS_CREDS if it needs credentials). It
// creates a stream of its own on the natsoutboxtest subjects and deletes it.
// Use a disposable server.
//
//	docker run --rm -p 127.0.0.1:4222:4222 nats -js
//	GOX_NATS_URL=nats://127.0.0.1:4222 go test -tags integration -run Integration ./natsoutbox
func TestIntegration(t *testing.T) {
	url := os.Getenv("GOX_NATS_URL")
	if url == "" {
		t.Skip("GOX_NATS_URL is not set")
	}
	var natsOpts []nats.Option
	var opts []natsoutbox.Option
	if creds := os.Getenv("GOX_NATS_CREDS"); creds != "" {
		natsOpts = append(natsOpts, nats.UserCredentials(creds))
		opts = append(opts, natsoutbox.WithCredsFile(creds))
	}
	nc, err := nats.Connect(url, natsOpts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	stream := "NATSOUTBOXTEST_" + rand.Text()
	if _, err := js.CreateStream(t.Context(), jetstream.StreamConfig{
		Name:       stream,
		Subjects:   []string{natsoutboxtest.SubjectPrefix + ">"},
		Storage:    jetstream.MemoryStorage,
		MaxMsgSize: 1024,
	}); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if err := js.DeleteStream(context.Background(), stream); err != nil {
			t.Error(err)
		}
	})

	natsoutboxtest.Run(t, func(*testing.T) natsoutbox.JetStream { return js })

	p, err := natsoutbox.Connect(t.Context(), url, append(opts, natsoutbox.WithStream(stream))...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(p.Close)
	m := message()
	m.ID = strings.ToLower(rand.Text())
	m.Subject = natsoutboxtest.SubjectPrefix + "publisher"
	for range 2 {
		if err := p.Publish(t.Context(), m); err != nil {
			t.Fatal(err)
		}
	}
	m.ID += "-large"
	m.Payload = make([]byte, 4096)
	if err := p.Publish(t.Context(), m); !errors.Is(err, natsoutbox.ErrPayloadTooLarge) {
		t.Errorf("above max_msg_size = %v, want ErrPayloadTooLarge", err)
	}
	m.Payload, m.Subject = nil, "natsoutboxtest_no_stream.x"
	if err := p.Publish(t.Context(), m); !errors.Is(err, jetstream.ErrNoStreamResponse) || natsoutbox.IsPermanent(err) {
		t.Errorf("no stream = %v, want a temporary ErrNoStreamResponse", err)
	}
}
