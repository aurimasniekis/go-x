package relay_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"time"

	"github.com/aurimasniekis/go-x/network/relay"
)

// A gateway and the relay of one workload. Both run here over loopback; the
// workload is the last part, and it is an ordinary TCP client.
func Example() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serverTLS, clientTLS := exampleTLS() // your certificate, and its authority

	// The gateway side: one listener for the relays, checking their tokens.
	inner, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Println(err)
		return
	}
	listener, err := relay.NewListener(inner, serverTLS, relay.WithAuthorizer(
		func(_ context.Context, token string, _ relay.Service, _ netip.AddrPort) error {
			if token != "lease-1" {
				return errors.New("unknown token")
			}
			return nil
		}))
	if err != nil {
		fmt.Println(err)
		return
	}
	go func() { _ = listener.Serve(ctx) }()
	go func() {
		conn, err := listener.Service(relay.TCP).Accept()
		if err != nil {
			return
		}
		defer func() { _ = conn.Close() }()
		request, err := io.ReadAll(conn) // ends when the workload half-closes
		if err != nil {
			return
		}
		_, _ = fmt.Fprintf(conn, "got %q", request)
	}()

	// The relay side. In a deployment Listen is the relay's address on the
	// workload's network; ListenStream is replaced only to learn a free port.
	address := make(chan string, 1)
	go func() {
		err := relay.Run(ctx, relay.ClientConfig{
			Listen:  netip.MustParseAddr("127.0.0.1"),
			Ports:   []uint16{443},
			Gateway: inner.Addr().String(),
			TLS:     clientTLS,
			Token:   func(context.Context) (string, error) { return "lease-1", nil },
			ListenStream: func(ctx context.Context, network, _ string) (net.Listener, error) {
				l, err := (&net.ListenConfig{}).Listen(ctx, network, "127.0.0.1:0")
				if err == nil {
					address <- l.Addr().String()
				}
				return l, err
			},
		})
		if !errors.Is(err, context.Canceled) {
			fmt.Println(err)
			return
		}
	}()

	// The workload.
	conn, err := (&net.Dialer{Timeout: time.Minute}).DialContext(ctx, "tcp", <-address)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = conn.Close() }()
	_, _ = io.WriteString(conn, "hello")
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.CloseWrite()
	}
	answer, err := io.ReadAll(conn)
	if err != nil {
		fmt.Println(err)
		return
	}
	fmt.Println(string(answer))
	// Output: got "hello"
}

// Without an authorizer the gateway checks the token itself, before it reads or
// writes. Closing the stream then refuses it, and the relay has sent nothing of
// the workload.
func ExampleConn_Token() {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serverTLS, clientTLS := exampleTLS()
	inner, err := (&net.ListenConfig{}).Listen(ctx, "tcp", "127.0.0.1:0")
	if err != nil {
		fmt.Println(err)
		return
	}
	listener, err := relay.NewListener(inner, serverTLS)
	if err != nil {
		fmt.Println(err)
		return
	}
	go func() { _ = listener.Serve(ctx) }()

	address := exampleRelay(ctx, inner.Addr().String(), clientTLS, "lease-of-yesterday")
	conn, err := (&net.Dialer{Timeout: time.Minute}).DialContext(ctx, "tcp", address)
	if err != nil {
		fmt.Println(err)
		return
	}
	defer func() { _ = conn.Close() }()

	accepted, err := listener.Service(relay.TCP).Accept()
	if err != nil {
		fmt.Println(err)
		return
	}
	stream, ok := accepted.(*relay.Conn)
	if !ok {
		fmt.Println("not a relayed connection")
		return
	}
	if stream.Token() != "lease-of-today" {
		fmt.Println("refused a", stream.Service(), "stream")
		_ = stream.Close()
	}
	// Output: refused a tcp stream
}
