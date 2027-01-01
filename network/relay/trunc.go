package relay

import (
	"io"
	"net"
	"sync/atomic"
)

// watchedConn is the connection under TLS. It notes that the peer ended it.
//
// crypto/tls reports a connection closed between two records as io.EOF, the
// same as one ended by close_notify. The two differ in what they had to read:
// close_notify is complete before the end of the connection is looked at.
type watchedConn struct {
	net.Conn

	ended atomic.Bool
}

func (c *watchedConn) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if err == io.EOF { //nolint:errorlint // net.Conn returns EOF itself
		c.ended.Store(true)
	}
	return n, err //nolint:wrapcheck // crypto/tls compares io.EOF and inspects net.Error
}

// end turns the io.EOF of a stream cut without close_notify into
// io.ErrUnexpectedEOF, so that it is not taken for a complete one.
func (c *watchedConn) end(err error) error {
	if err == io.EOF && c.ended.Load() { //nolint:errorlint // crypto/tls returns EOF itself
		return io.ErrUnexpectedEOF
	}
	return err
}
