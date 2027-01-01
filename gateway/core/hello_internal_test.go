package gateway

import (
	"bytes"
	"errors"
	"io"
	"net"
	"testing"
	"time"
)

// bytesConn is a connection that has sent data and then ends.
type bytesConn struct {
	net.Conn
	r       io.Reader
	written int
}

func (c *bytesConn) Read(p []byte) (int, error)  { return c.r.Read(p) }
func (c *bytesConn) Write(p []byte) (int, error) { c.written += len(p); return len(p), nil }
func (c *bytesConn) Close() error                { return nil }
func (c *bytesConn) SetDeadline(time.Time) error { return nil }

// A hello cut into many small records would take far more than it says: the
// bound is on what is read.
func TestReadHelloIsBounded(t *testing.T) {
	t.Parallel()
	// A ClientHello of 65000 bytes, one byte in each record.
	message := append([]byte{1, 0, 0xfd, 0xe8}, make([]byte, 65000)...)
	var stream []byte
	for _, b := range message {
		stream = append(stream, 22, 3, 1, 0, 1, b)
	}
	source := bytes.NewReader(stream)
	c := &bytesConn{r: source}
	_, err := readHello(c)
	if !errors.Is(err, errHelloTooLarge) {
		t.Errorf("readHello: %v", err)
	}
	if read := len(stream) - source.Len(); read > maxHello {
		t.Errorf("read %d bytes", read)
	}
	if c.written != 0 {
		t.Errorf("wrote %d bytes", c.written)
	}
}

// Both extensions that can hide the server name are noticed.
func TestReadHelloSeesHiddenNames(t *testing.T) {
	t.Parallel()
	for name, extension := range map[string]uint16{"none": 0x0a0a, "ECH": extensionECH, "ESNI": extensionESNI} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// version, random, no session, one cipher suite, no compression
			body := append([]byte{3, 3}, make([]byte, 32)...)
			body = append(body, 0, 0, 2, 0x13, 0x01, 1, 0,
				// one empty extension
				0, 4, byte(extension>>8), byte(extension), 0, 0)
			message := append([]byte{1, 0, 0, byte(len(body))}, body...)
			record := append([]byte{22, 3, 1, 0, byte(len(message))}, message...)
			hello, err := readHello(&bytesConn{r: bytes.NewReader(record)})
			if err != nil || hello.hidden != (name != "none") {
				t.Errorf("hidden %v, %v", hello.hidden, err)
			}
		})
	}
}

func FuzzReadHello(f *testing.F) {
	f.Add([]byte("GET / HTTP/1.1\r\n\r\n"))
	f.Add([]byte{22, 3, 1, 0, 4, 1, 0, 0, 0})
	f.Add([]byte{22, 3, 1, 0x40, 0x00, 1, 0x01, 0x10, 0x00})
	f.Fuzz(func(t *testing.T, data []byte) {
		source := bytes.NewReader(data)
		c := &bytesConn{r: source}
		hello, err := readHello(c)
		if c.written != 0 {
			t.Errorf("wrote %d bytes", c.written)
		}
		if read := len(data) - source.Len(); read > maxHello {
			t.Errorf("read %d bytes", read)
		}
		// What was read is given back as it was, to be served or forwarded.
		if err == nil && !bytes.HasPrefix(data, hello.read) {
			t.Error("the bytes to replay are not those that came")
		}
	})
}
