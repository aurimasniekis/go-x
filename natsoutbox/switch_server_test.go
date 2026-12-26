package natsoutbox_test

import (
	"context"
	"errors"
	"fmt"
	"net"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/nats-io/nkeys"

	"github.com/aurimasniekis/go-x/natsoutbox"
	"github.com/aurimasniekis/go-x/outbox"
)

// startServer runs a NATS server with JetStream on loopback. A zero port
// means a free one.
func startServer(t *testing.T, opts server.Options) *server.Server {
	t.Helper()
	opts.Host, opts.NoLog, opts.NoSigs, opts.JetStream = "127.0.0.1", true, true, true
	if opts.Port == 0 {
		opts.Port = server.RANDOM_PORT
	}
	if opts.StoreDir == "" {
		opts.StoreDir = t.TempDir()
	}
	s, err := server.NewServer(&opts)
	if err != nil {
		t.Fatal(err)
	}
	s.Start()
	t.Cleanup(func() {
		s.Shutdown()
		s.WaitForShutdown()
	})
	if !s.ReadyForConnections(30 * time.Second) {
		t.Fatal("the server did not start")
	}
	return s
}

// createStream makes the stream EVENTS and returns a function that counts its
// messages.
func createStream(t *testing.T, url string, opts ...nats.Option) func() uint64 {
	t.Helper()
	nc, err := nats.Connect(url, opts...)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(nc.Close)
	js, err := jetstream.New(nc)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := js.CreateStream(t.Context(), jetstream.StreamConfig{Name: "EVENTS", Subjects: []string{"orders.>"}})
	if err != nil {
		t.Fatal(err)
	}
	return func() uint64 {
		info, err := stream.Info(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return info.State.Msgs
	}
}

type settings struct {
	url   string
	creds []byte
}

func natsSwitch(t *testing.T, opts ...natsoutbox.Option) *natsoutbox.Switch[settings] {
	t.Helper()
	sw, err := natsoutbox.NewSwitch(func(ctx context.Context, s settings) (natsoutbox.Conn, error) {
		p, err := natsoutbox.Connect(ctx, s.url, append([]natsoutbox.Option{
			natsoutbox.WithCreds(s.creds), natsoutbox.WithStream("EVENTS"), natsoutbox.WithAckWait(30 * time.Second),
		}, opts...)...)
		if err != nil {
			return nil, err
		}
		return p, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(sw.Close)
	return sw
}

func send(ctx context.Context, sw *natsoutbox.Switch[settings], id string) error {
	return sw.Publish(ctx, outbox.Message{ID: id, Subject: "orders.created"})
}

func TestSwitchChangedURL(t *testing.T) {
	t.Parallel()
	one, two := startServer(t, server.Options{}), startServer(t, server.Options{})
	countOne, countTwo := createStream(t, one.ClientURL()), createStream(t, two.ClientURL())
	sw := natsSwitch(t)
	for i, url := range []string{one.ClientURL(), two.ClientURL()} {
		if err := sw.Apply(t.Context(), settings{url: url}); err != nil {
			t.Fatal(err)
		}
		if err := send(t.Context(), sw, strconv.Itoa(i)); err != nil {
			t.Fatal(err)
		}
	}
	if a, b := countOne(), countTwo(); a != 1 || b != 1 {
		t.Errorf("stored %d and %d messages, want 1 and 1", a, b)
	}
	if got := sw.Status().State; got != natsoutbox.StateConnected {
		t.Errorf("state = %v", got)
	}
}

func TestSwitchPublishDuringSwap(t *testing.T) {
	t.Parallel()
	s := startServer(t, server.Options{})
	count := createStream(t, s.ClientURL())
	sw := natsSwitch(t)
	if err := sw.Apply(t.Context(), settings{url: s.ClientURL()}); err != nil {
		t.Fatal(err)
	}

	const publishers, each = 4, 25
	var wg sync.WaitGroup
	for p := range publishers {
		wg.Go(func() {
			for i := range each {
				if err := send(t.Context(), sw, fmt.Sprintf("%d-%d", p, i)); err != nil {
					t.Error(err)
				}
			}
		})
	}
	for range 5 {
		if err := sw.Apply(t.Context(), settings{url: s.ClientURL()}); err != nil {
			t.Fatal(err)
		}
	}
	wg.Wait()
	if got := count(); got != publishers*each {
		t.Errorf("stored %d messages, want %d", got, publishers*each)
	}
}

func TestSwitchServerRestart(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	first := startServer(t, server.Options{StoreDir: dir})
	addr, ok := first.Addr().(*net.TCPAddr)
	if !ok {
		t.Fatal("no TCP address")
	}
	count := createStream(t, first.ClientURL(), nats.MaxReconnects(-1), nats.ReconnectWait(10*time.Millisecond))
	lost, back := make(chan struct{}, 1), make(chan struct{}, 1)
	sw := natsSwitch(t, natsoutbox.WithNATSOptions(
		nats.ReconnectWait(10*time.Millisecond),
		nats.DisconnectErrHandler(func(*nats.Conn, error) {
			select {
			case lost <- struct{}{}:
			default:
			}
		}),
		nats.ReconnectHandler(func(*nats.Conn) { back <- struct{}{} }),
	))
	if err := sw.Apply(t.Context(), settings{url: first.ClientURL()}); err != nil {
		t.Fatal(err)
	}

	first.Shutdown()
	first.WaitForShutdown()
	<-lost
	if got := sw.Status().State; got != natsoutbox.StateDisconnected {
		t.Errorf("state = %v, want disconnected", got)
	}
	if err := send(t.Context(), sw, "down"); !errors.Is(err, natsoutbox.ErrNotConnected) {
		t.Errorf("publish = %v, want ErrNotConnected", err)
	}

	startServer(t, server.Options{StoreDir: dir, Port: addr.Port})
	<-back
	if got := sw.Status().State; got != natsoutbox.StateConnected {
		t.Errorf("state = %v, want connected", got)
	}
	if err := send(t.Context(), sw, "up"); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 1 {
		t.Errorf("stored %d messages, want 1", n)
	}
}

// authority is a server in operator mode with one account, whose users can be
// revoked.
type authority struct {
	t        *testing.T
	operator nkeys.KeyPair
	account  nkeys.KeyPair
	claims   *jwt.AccountClaims
}

func (a *authority) public(kp nkeys.KeyPair) string {
	a.t.Helper()
	pub, err := kp.PublicKey()
	if err != nil {
		a.t.Fatal(err)
	}
	return pub
}

func (a *authority) key(create func() (nkeys.KeyPair, error)) nkeys.KeyPair {
	a.t.Helper()
	kp, err := create()
	if err != nil {
		a.t.Fatal(err)
	}
	return kp
}

// user returns the public key and the credentials of a new user.
func (a *authority) user() (string, []byte) {
	a.t.Helper()
	kp := a.key(nkeys.CreateUser)
	token, err := jwt.NewUserClaims(a.public(kp)).Encode(a.account)
	if err != nil {
		a.t.Fatal(err)
	}
	seed, err := kp.Seed()
	if err != nil {
		a.t.Fatal(err)
	}
	creds, err := jwt.FormatUserConfig(token, seed)
	if err != nil {
		a.t.Fatal(err)
	}
	return a.public(kp), creds
}

func (a *authority) encode() string {
	a.t.Helper()
	token, err := a.claims.Encode(a.operator)
	if err != nil {
		a.t.Fatal(err)
	}
	return token
}

func TestSwitchChangedCredentials(t *testing.T) {
	t.Parallel()
	a := &authority{t: t}
	a.operator, a.account = a.key(nkeys.CreateOperator), a.key(nkeys.CreateAccount)
	a.claims = jwt.NewAccountClaims(a.public(a.account))
	a.claims.Limits.JetStreamLimits = jwt.JetStreamLimits{MemoryStorage: -1, DiskStorage: -1, Streams: -1, Consumer: -1}
	resolver := &server.MemAccResolver{}
	if err := resolver.Store(a.claims.Subject, a.encode()); err != nil {
		t.Fatal(err)
	}
	// JetStream needs a system account.
	system := jwt.NewAccountClaims(a.public(a.key(nkeys.CreateAccount)))
	systemToken, err := system.Encode(a.operator)
	if err != nil {
		t.Fatal(err)
	}
	if err := resolver.Store(system.Subject, systemToken); err != nil {
		t.Fatal(err)
	}
	s := startServer(t, server.Options{
		TrustedKeys: []string{a.public(a.operator)}, AccountResolver: resolver, SystemAccount: system.Subject,
	})

	oldUser, oldCreds := a.user()
	_, newCreds := a.user()
	admin := a.key(nkeys.CreateUser) // creates the stream
	adminToken, err := jwt.NewUserClaims(a.public(admin)).Encode(a.account)
	if err != nil {
		t.Fatal(err)
	}
	adminSeed, err := admin.Seed()
	if err != nil {
		t.Fatal(err)
	}
	count := createStream(t, s.ClientURL(), nats.UserJWTAndSeed(adminToken, string(adminSeed)))

	sw := natsSwitch(t)
	if err := sw.Apply(t.Context(), settings{url: s.ClientURL(), creds: oldCreds}); err != nil {
		t.Fatal(err)
	}
	if err := send(t.Context(), sw, "old"); err != nil {
		t.Fatal(err)
	}
	if err := sw.Apply(t.Context(), settings{url: s.ClientURL(), creds: newCreds}); err != nil {
		t.Fatal(err)
	}

	a.claims.Revoke(oldUser)
	account, err := s.LookupAccount(a.claims.Subject)
	if err != nil {
		t.Fatal(err)
	}
	updated, err := jwt.DecodeAccountClaims(a.encode())
	if err != nil {
		t.Fatal(err)
	}
	s.UpdateAccountClaims(account, updated)
	if err := send(t.Context(), sw, "new"); err != nil {
		t.Fatal(err)
	}

	// The revoked credentials are bad now: the new connection stays.
	err = sw.Apply(t.Context(), settings{url: s.ClientURL(), creds: oldCreds})
	if err == nil {
		t.Fatal("applied revoked credentials")
	}
	got := sw.Status()
	if got.State != natsoutbox.StateConnected || got.LastError == "" {
		t.Errorf("status = %+v", got)
	}
	for line := range strings.Lines(string(oldCreds)) {
		if line = strings.TrimSpace(line); len(line) > 40 && !strings.ContainsAny(line, " *-") && strings.Contains(got.LastError, line) {
			t.Error("LastError holds the credentials")
		}
	}
	if err := send(t.Context(), sw, "still"); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 3 {
		t.Errorf("stored %d messages, want 3", n)
	}
}

func TestConnectCreds(t *testing.T) {
	t.Parallel()
	a := &authority{t: t}
	a.account = a.key(nkeys.CreateAccount)
	_, creds := a.user()
	jwtOnly, _, _ := strings.Cut(string(creds), "************")
	for _, tc := range []struct {
		name string
		opts []natsoutbox.Option
	}{
		{"not credentials", []natsoutbox.Option{natsoutbox.WithCreds([]byte("s3cr3t-value"))}},
		{"no seed", []natsoutbox.Option{natsoutbox.WithCreds([]byte(jwtOnly))}},
		{"file too", []natsoutbox.Option{natsoutbox.WithCreds(creds), natsoutbox.WithCredsFile("app.creds")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := natsoutbox.Connect(t.Context(), "nats://127.0.0.1:1", tc.opts...)
			if !errors.Is(err, natsoutbox.ErrInvalidOption) || strings.Contains(err.Error(), "s3cr3t") {
				t.Errorf("Connect = %v, want ErrInvalidOption without the value", err)
			}
		})
	}
	if _, err := natsoutbox.NewFromConn(&nats.Conn{}, natsoutbox.WithCreds(creds)); !errors.Is(err, natsoutbox.ErrInvalidOption) {
		t.Errorf("NewFromConn = %v, want ErrInvalidOption", err)
	}
}

func TestPublisherConnected(t *testing.T) {
	t.Parallel()
	s := startServer(t, server.Options{})
	p, err := natsoutbox.Connect(t.Context(), s.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	nc, err := nats.Connect(s.ClientURL())
	if err != nil {
		t.Fatal(err)
	}
	defer nc.Close()
	borrowed, err := natsoutbox.NewFromConn(nc)
	if err != nil {
		t.Fatal(err)
	}
	if !p.Connected() || !borrowed.Connected() {
		t.Error("not connected")
	}
	p.Close()
	nc.Close()
	if p.Connected() || borrowed.Connected() {
		t.Error("connected after close")
	}
}
