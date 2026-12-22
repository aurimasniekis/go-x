package natsoutboxtest

import (
	"crypto/rand"
	"strings"
	"testing"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/aurimasniekis/go-x/natsoutbox"
)

// SubjectPrefix starts every subject [Run] publishes to. The stream behind a
// JetStream under test must capture SubjectPrefix + ">".
const SubjectPrefix = "natsoutboxtest."

// Run checks what natsoutbox relies on: an acknowledgement names the stream,
// a repeated Nats-Msg-Id is reported as a duplicate, and a wrong
// Nats-Expected-Stream is refused. newX is called once per subtest.
func Run(t *testing.T, newX func(t *testing.T) natsoutbox.JetStream) {
	t.Helper()
	message := func() *nats.Msg {
		id := strings.ToLower(rand.Text())
		return &nats.Msg{
			Subject: SubjectPrefix + id,
			Header:  nats.Header{jetstream.MsgIDHeader: []string{id}},
			Data:    []byte("payload"),
		}
	}
	t.Run("duplicate message ID", func(t *testing.T) {
		js, m := newX(t), message()
		first, err := js.PublishMsg(t.Context(), m)
		if err != nil {
			t.Fatalf("first publish: %v", err)
		}
		if first.Stream == "" || first.Duplicate {
			t.Fatalf("first ack = %+v, want a stream and no duplicate", first)
		}
		second, err := js.PublishMsg(t.Context(), m)
		if err != nil {
			t.Fatalf("second publish: %v", err)
		}
		if !second.Duplicate || second.Stream != first.Stream || second.Sequence != first.Sequence {
			t.Fatalf("second ack = %+v, want a duplicate of %+v", second, first)
		}
	})
	t.Run("wrong expected stream", func(t *testing.T) {
		js, m := newX(t), message()
		m.Header[jetstream.ExpectedStreamHeader] = []string{"NATSOUTBOXTEST_NO_SUCH_STREAM"}
		if ack, err := js.PublishMsg(t.Context(), m); err == nil {
			t.Fatalf("publish = %+v, want an error", ack)
		}
	})
}
