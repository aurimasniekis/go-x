package natsoutbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"

	"github.com/aurimasniekis/go-x/outbox"
)

// DefaultAckWait is how long [Publisher.Publish] waits for the stream's
// acknowledgement unless [WithAckWait] says otherwise. It is below the outbox
// relay's default publish timeout.
const DefaultAckWait = 5 * time.Second

// JetStream is what a [Publisher] needs of JetStream. jetstream.JetStream
// satisfies it, and so does the fake of package natsoutboxtest.
type JetStream interface {
	// PublishMsg sends msg and returns the stream's acknowledgement.
	PublishMsg(ctx context.Context, msg *nats.Msg, opts ...jetstream.PublishOpt) (*jetstream.PubAck, error)
}

// Publisher publishes outbox messages to JetStream. It implements
// outbox.Publisher and is safe for concurrent use.
type Publisher struct {
	js      JetStream
	conn    *nats.Conn // set only when Connect owns it
	subject SubjectFunc
	ackWait time.Duration
	stream  string
	onAck   func(context.Context, outbox.Message, jetstream.PubAck)
}

var (
	_ outbox.Publisher = (*Publisher)(nil)
	_ Conn             = (*Publisher)(nil)
)

// Option configures a [Publisher].
type Option func(*config)

type config struct {
	Publisher

	creds      string
	credsBytes []byte
	natsOpts   []nats.Option
}

// WithSubject sets how a message becomes a subject (default: the message's
// Subject as it is). A nil function is ignored.
func WithSubject(f SubjectFunc) Option {
	return func(c *config) {
		if f != nil {
			c.subject = f
		}
	}
}

// WithAckWait sets how long one publish waits for the acknowledgement
// (default [DefaultAckWait]). It must be positive. A sooner deadline of the
// context passed to Publish wins, so keep it below the relay's
// outbox.WithTimeout.
func WithAckWait(d time.Duration) Option { return func(c *config) { c.ackWait = d } }

// WithStream names the stream that must store the messages. The server then
// rejects a publish whose subject belongs to another stream, and the
// acknowledgement is checked against the name. By default any stream that
// captures the subject is accepted. An empty name means no check.
func WithStream(name string) Option { return func(c *config) { c.stream = name } }

// WithAckHook sets a function called after each acknowledged publish, for
// example to count duplicates (ack.Duplicate). It runs on the publishing
// goroutine before Publish returns. A nil function is ignored.
func WithAckHook(f func(context.Context, outbox.Message, jetstream.PubAck)) Option {
	return func(c *config) {
		if f != nil {
			c.onAck = f
		}
	}
}

// WithCredsFile makes [Connect] authenticate with a NATS credentials file
// (user JWT and NKey seed). The file is read on every connect and reconnect,
// so it can be rotated in place. Only Connect accepts this option, and not
// together with [WithCreds].
func WithCredsFile(path string) Option { return func(c *config) { c.creds = path } }

// WithCreds makes [Connect] authenticate with the contents of a NATS
// credentials file (user JWT and NKey seed), for credentials kept elsewhere
// than in a file, such as in a database. The bytes are copied and stay the
// same for the life of the connection: to rotate them, connect again (see
// [Switch]). Empty creds mean none. Connect returns an error wrapping
// [ErrInvalidOption], which does not quote them, when they hold no JWT and
// seed. Only Connect accepts this option, and not together with
// [WithCredsFile].
func WithCreds(creds []byte) Option {
	creds = bytes.Clone(creds)
	return func(c *config) { c.credsBytes = creds }
}

// WithNATSOptions passes options to nats.Connect, after the publisher's own,
// so they override them (TLS, name, reconnect behavior and so on). Only
// [Connect] accepts this option.
func WithNATSOptions(opts ...nats.Option) Option {
	return func(c *config) { c.natsOpts = append(c.natsOpts, opts...) }
}

func newConfig(opts []Option) (*config, error) {
	c := &config{}
	c.subject = func(m outbox.Message) (string, error) { return m.Subject, nil }
	c.ackWait = DefaultAckWait
	for _, o := range opts {
		if o != nil {
			o(c)
		}
	}
	if c.ackWait <= 0 {
		return nil, fmt.Errorf("%w: ack wait %v", ErrInvalidOption, c.ackWait)
	}
	return c, nil
}

// New returns a publisher that sends through js, which the application
// created and closes. It returns an error wrapping [ErrInvalidOption] when js
// is nil, an option is out of range, or [WithCredsFile], [WithCreds] or
// [WithNATSOptions] is given.
func New(js JetStream, opts ...Option) (*Publisher, error) {
	c, err := newConfig(opts)
	if err != nil {
		return nil, err
	}
	if js == nil {
		return nil, fmt.Errorf("%w: nil JetStream", ErrInvalidOption)
	}
	if c.creds != "" || len(c.credsBytes) > 0 || len(c.natsOpts) > 0 {
		return nil, fmt.Errorf("%w: connection options apply to Connect only", ErrInvalidOption)
	}
	c.js = js
	p := c.Publisher
	return &p, nil
}

// NewFromConn returns a publisher that sends through JetStream over nc, which
// the application created and closes. For a JetStream domain or API prefix,
// make the context with package jetstream and use [New]. It returns errors as
// New does.
func NewFromConn(nc *nats.Conn, opts ...Option) (*Publisher, error) {
	if nc == nil {
		return nil, fmt.Errorf("%w: nil connection", ErrInvalidOption)
	}
	js, err := jetstream.New(nc)
	if err != nil {
		return nil, fmt.Errorf("natsoutbox: jetstream context: %w", err)
	}
	return New(js, opts...)
}

// Connect dials url (one server URL, or several separated by commas) and
// returns a publisher that owns the connection: call [Publisher.Close] when
// done. It reconnects without limit unless [WithNATSOptions] says otherwise,
// and fails if the server cannot be reached now (pass
// nats.RetryOnFailedConnect(true) to start anyway). It returns an error
// wrapping ctx's when ctx ends first, one wrapping [ErrInvalidOption] for a
// bad option, and the nats.go error otherwise.
func Connect(ctx context.Context, url string, opts ...Option) (*Publisher, error) {
	c, err := newConfig(opts)
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(url) == "" {
		return nil, fmt.Errorf("%w: empty server URL", ErrInvalidOption)
	}
	natsOpts := []nats.Option{nats.MaxReconnects(-1)}
	if c.creds != "" {
		natsOpts = append(natsOpts, nats.UserCredentials(c.creds))
	}
	if len(c.credsBytes) > 0 {
		if c.creds != "" {
			return nil, fmt.Errorf("%w: both a credentials file and credentials", ErrInvalidOption)
		}
		if err := checkCreds(c.credsBytes); err != nil {
			return nil, err
		}
		natsOpts = append(natsOpts, nats.UserCredentialBytes(c.credsBytes))
	}
	nc, err := dial(ctx, url, append(natsOpts, c.natsOpts...))
	if err != nil {
		return nil, fmt.Errorf("natsoutbox: connect: %w", err)
	}
	js, err := jetstream.New(nc)
	if err != nil {
		nc.Close()
		return nil, fmt.Errorf("natsoutbox: jetstream context: %w", err)
	}
	c.js, c.conn = js, nc
	p := c.Publisher
	return &p, nil
}

// dial is nats.Connect bounded by ctx. A connection that comes up after ctx
// ended is closed.
func dial(ctx context.Context, url string, opts []nats.Option) (*nats.Conn, error) {
	if err := ctx.Err(); err != nil {
		return nil, fmt.Errorf("context ended: %w", err)
	}
	type result struct {
		nc  *nats.Conn
		err error
	}
	done := make(chan result, 1)
	go func() {
		nc, err := nats.Connect(url, opts...)
		done <- result{nc, err}
	}()
	select {
	case r := <-done:
		return r.nc, r.err
	case <-ctx.Done():
		go func() {
			if r := <-done; r.nc != nil {
				r.nc.Close()
			}
		}()
		return nil, fmt.Errorf("context ended: %w", ctx.Err())
	}
}

// Close closes the connection [Connect] opened; later publishes fail with
// nats.ErrConnectionClosed. For a publisher from [New] or [NewFromConn] it
// does nothing: the application owns the connection. It does not drain:
// call it after the relay stopped. It may be called more than once.
func (p *Publisher) Close() {
	if p.conn != nil {
		p.conn.Close()
	}
}

// Connected reports whether the connection to the server is up now. It is
// false while the client reconnects and after [Publisher.Close]. A publisher
// from [New] whose JetStream has no connection to ask (a Conn method
// returning *nats.Conn, as jetstream.JetStream has), such as the fake of
// package natsoutboxtest, always reports true.
func (p *Publisher) Connected() bool {
	nc := p.conn
	if js, ok := p.js.(interface{ Conn() *nats.Conn }); ok && nc == nil {
		nc = js.Conn()
	}
	return nc == nil || nc.IsConnected()
}

// Publish sends m and returns nil once the stream has stored it, or already
// had it (a duplicate by Nats-Msg-Id). Message.Headers are sent as NATS
// headers, except that Nats-Msg-Id is always m.ID; Message.Type is not sent
// unless the subject or a header carries it. m is not changed.
//
// Errors wrap [ErrInvalidSubject], [ErrInvalidMessage], [ErrPayloadTooLarge],
// [ErrAckTimeout], [ErrUnexpectedAck], the error of the [SubjectFunc], ctx's
// error or the nats.go error. [IsPermanent] tells which of them publishing
// again cannot fix.
func (p *Publisher) Publish(ctx context.Context, m outbox.Message) error {
	subject, err := p.subject(m)
	if err != nil {
		return classify(m.Subject, fmt.Errorf("map subject: %w", err))
	}
	if err := ValidateSubject(subject); err != nil {
		return classify(subject, err)
	}
	header, err := p.header(m)
	if err != nil {
		return classify(subject, err)
	}

	actx, cancel := context.WithTimeout(ctx, p.ackWait)
	defer cancel()
	ack, err := p.js.PublishMsg(actx, &nats.Msg{Subject: subject, Header: header, Data: m.Payload})
	switch {
	case err != nil:
		if ctx.Err() == nil && (errors.Is(err, context.DeadlineExceeded) || errors.Is(err, nats.ErrTimeout)) {
			err = fmt.Errorf("%w (waited up to %v): %w", ErrAckTimeout, p.ackWait, err)
		}
		return classify(subject, err)
	case ack == nil || ack.Stream == "":
		return classify(subject, fmt.Errorf("%w: it names no stream", ErrUnexpectedAck))
	case p.stream != "" && ack.Stream != p.stream:
		return classify(subject, fmt.Errorf("%w: stored in stream %q, want %q", ErrUnexpectedAck, ack.Stream, p.stream))
	}
	if p.onAck != nil {
		p.onAck(ctx, m, *ack)
	}
	return nil
}

// header builds the NATS headers of m. It rejects what nats.go would drop or
// rewrite on the wire.
func (p *Publisher) header(m outbox.Message) (nats.Header, error) {
	if m.ID == "" || !validValue(m.ID) || strings.TrimSpace(m.ID) != m.ID {
		return nil, fmt.Errorf("%w: ID %q cannot be a Nats-Msg-Id", ErrInvalidMessage, m.ID)
	}
	h := make(nats.Header, len(m.Headers)+2)
	for name, value := range m.Headers {
		if !validName(name) {
			return nil, fmt.Errorf("%w: header name %q", ErrInvalidMessage, name)
		}
		if !validValue(value) {
			return nil, fmt.Errorf("%w: value of header %q has a line break or NUL", ErrInvalidMessage, name)
		}
		if strings.EqualFold(name, jetstream.MsgIDHeader) ||
			p.stream != "" && strings.EqualFold(name, jetstream.ExpectedStreamHeader) {
			continue // set below
		}
		h[name] = []string{value}
	}
	h[jetstream.MsgIDHeader] = []string{m.ID}
	if p.stream != "" {
		h[jetstream.ExpectedStreamHeader] = []string{p.stream}
	}
	return h, nil
}

// checkCreds rejects credentials nats.go could not use, without quoting them.
func checkCreds(creds []byte) error {
	token, err := nkeys.ParseDecoratedJWT(creds)
	if err != nil || !strings.HasPrefix(token, "eyJ") {
		return fmt.Errorf("%w: credentials hold no user JWT", ErrInvalidOption)
	}
	kp, err := nkeys.ParseDecoratedNKey(creds)
	if err != nil {
		return fmt.Errorf("%w: credentials hold no NKey seed", ErrInvalidOption)
	}
	kp.Wipe()
	return nil
}

// validName reports whether s is an HTTP header field name (RFC 9110 token),
// which is what nats.go writes.
func validName(s string) bool {
	const punct = "!#$%&'*+-.^_|~`"
	for _, r := range s {
		alnum := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
		if !alnum && !strings.ContainsRune(punct, r) {
			return false
		}
	}
	return s != ""
}

func validValue(s string) bool { return !strings.ContainsAny(s, "\r\n\x00") }
