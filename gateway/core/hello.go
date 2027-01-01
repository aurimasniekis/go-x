package gateway

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"net"
	"slices"
)

// maxHello bounds what is read of a connection before its ClientHello is
// complete.
const maxHello = 64 << 10

// The TLS extensions that hide the server name: encrypted_client_hello (RFC
// 9849) and the draft encrypted_server_name before it.
const (
	extensionECH  = 0xfe0d
	extensionESNI = 0xffce
)

// clientHello is what the gateway takes from a ClientHello.
type clientHello struct {
	serverName string
	// hidden reports that the hello may name another server than it says.
	hidden bool
	// read is every byte taken from the connection, to be read again by
	// whoever serves or forwards it.
	read []byte
}

// helloConn lets crypto/tls parse a ClientHello: what is read is kept, what
// would be written is dropped, so that the client gets no answer.
type helloConn struct {
	net.Conn
	read bytes.Buffer
}

// Read reads from the connection, up to maxHello bytes in all.
func (c *helloConn) Read(p []byte) (int, error) {
	left := maxHello - c.read.Len()
	if left <= 0 {
		return 0, errHelloTooLarge
	}
	n, err := c.Conn.Read(p[:min(len(p), left)])
	c.read.Write(p[:n])
	return n, err //nolint:wrapcheck // a Reader returns io.EOF as it is
}

// Write drops p.
func (c *helloConn) Write(p []byte) (int, error) { return len(p), nil }

// Close leaves the connection open.
func (c *helloConn) Close() error { return nil }

// readHello reads the ClientHello that a TLS connection starts with. It writes
// nothing to c. The caller sets the read deadline.
func readHello(c net.Conn) (clientHello, error) {
	conn := &helloConn{Conn: c}
	var (
		hello  clientHello
		parsed bool
	)
	// The handshake is stopped as soon as the hello is parsed.
	server := tls.Server(conn, &tls.Config{
		MinVersion: tls.VersionTLS12,
		GetConfigForClient: func(h *tls.ClientHelloInfo) (*tls.Config, error) {
			parsed = true
			hello.serverName = h.ServerName
			hello.hidden = slices.Contains(h.Extensions, extensionECH) || slices.Contains(h.Extensions, extensionESNI)
			return nil, errHelloRead
		},
	})
	// The deadline of the connection and closing it end the read.
	err := server.HandshakeContext(context.Background())
	hello.read = conn.read.Bytes()
	switch {
	case parsed && errors.Is(err, errHelloRead):
		return hello, nil
	case err == nil:
		return clientHello{}, errHelloIncomplete
	}
	return clientHello{}, fmt.Errorf("gateway: ClientHello: %w", err)
}
