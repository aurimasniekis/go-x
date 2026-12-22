package natsoutboxtest

import (
	"context"
	"fmt"
	"slices"
	"sync"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/aurimasniekis/go-x/natsoutbox"
)

// DefaultStream is the stream name a [JetStream] acknowledges with unless its
// Stream field says otherwise.
const DefaultStream = "EVENTS"

// errCodeWrongStream is the JetStream API error code for a publish whose
// Nats-Expected-Stream names another stream.
const errCodeWrongStream jetstream.ErrorCode = 10060

// JetStream is an in-memory stream. The zero value is ready to use and it is
// safe for concurrent use.
type JetStream struct {
	// Stream is the stream name in acknowledgements (default
	// [DefaultStream]). Set it before the first publish.
	Stream string

	mu       sync.Mutex
	stored   []*nats.Msg
	ids      map[string]uint64
	next     []error
	outage   error
	loseAcks int
	stall    bool
}

var _ natsoutbox.JetStream = (*JetStream)(nil)

// PublishMsg stores a copy of msg and acknowledges it. A Nats-Msg-Id seen
// before is not stored again: the ack has Duplicate set and the first
// sequence number. A Nats-Expected-Stream header naming another stream gives
// a *jetstream.APIError. It returns ctx's error when ctx has ended, and the
// errors set up with [JetStream.FailNext], [JetStream.SetError],
// [JetStream.LoseAcks] and [JetStream.Stall]. The options are ignored.
func (j *JetStream) PublishMsg(ctx context.Context, msg *nats.Msg, _ ...jetstream.PublishOpt) (*jetstream.PubAck, error) {
	j.mu.Lock()
	if j.stall {
		j.mu.Unlock()
		<-ctx.Done()
		return nil, fmt.Errorf("natsoutboxtest: stalled: %w", ctx.Err())
	}
	defer j.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("natsoutboxtest: publish: %w", err)
	}
	if len(j.next) > 0 {
		err := j.next[0]
		j.next = j.next[1:]
		if err != nil {
			return nil, err
		}
	}
	if j.outage != nil {
		return nil, j.outage
	}
	stream := j.Stream
	if stream == "" {
		stream = DefaultStream
	}
	if want := msg.Header.Get(jetstream.ExpectedStreamHeader); want != "" && want != stream {
		return nil, fmt.Errorf("natsoutboxtest: %w", &jetstream.APIError{
			Code: 400, ErrorCode: errCodeWrongStream, Description: "expected stream does not match",
		})
	}
	ack := &jetstream.PubAck{Stream: stream}
	id := msg.Header.Get(jetstream.MsgIDHeader)
	if seq, ok := j.ids[id]; ok && id != "" {
		ack.Sequence, ack.Duplicate = seq, true
	} else {
		j.stored = append(j.stored, clone(msg))
		ack.Sequence = uint64(len(j.stored))
		if j.ids == nil {
			j.ids = map[string]uint64{}
		}
		j.ids[id] = ack.Sequence
	}
	if j.loseAcks > 0 {
		j.loseAcks--
		return nil, fmt.Errorf("natsoutboxtest: ack lost: %w", nats.ErrTimeout)
	}
	return ack, nil
}

// Messages returns copies of the stored messages in the order they arrived.
// Duplicates are not among them.
func (j *JetStream) Messages() []*nats.Msg {
	j.mu.Lock()
	defer j.mu.Unlock()
	out := make([]*nats.Msg, len(j.stored))
	for i, m := range j.stored {
		out[i] = clone(m)
	}
	return out
}

// FailNext makes the next publishes return errs, one each and in order,
// without storing anything. A nil entry lets that publish through. Useful
// values are jetstream.ErrNoStreamResponse, nats.ErrConnectionClosed and
// nats.ErrMaxPayload.
func (j *JetStream) FailNext(errs ...error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.next = append(j.next, errs...)
}

// SetError makes every publish return err without storing anything, as during
// an outage, until it is called with nil.
func (j *JetStream) SetError(err error) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.outage = err
}

// LoseAcks makes the next n publishes store their message and then return an
// error wrapping nats.ErrTimeout, as when the acknowledgement is lost.
func (j *JetStream) LoseAcks(n int) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.loseAcks = n
}

// Stall makes publishes block until their context ends and store nothing,
// while on is true. Publishes already blocked stay blocked until their
// context ends.
func (j *JetStream) Stall(on bool) {
	j.mu.Lock()
	defer j.mu.Unlock()
	j.stall = on
}

func clone(m *nats.Msg) *nats.Msg {
	c := &nats.Msg{Subject: m.Subject, Data: slices.Clone(m.Data)}
	if m.Header != nil {
		c.Header = make(nats.Header, len(m.Header))
		for k, v := range m.Header {
			c.Header[k] = slices.Clone(v)
		}
	}
	return c
}
