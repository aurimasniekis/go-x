package gateway_test

import (
	"bufio"
	"net"
	"net/http"
	"testing"
)

// readResponse reads one response without reading past it.
func readResponse(t *testing.T, conn net.Conn) *http.Response {
	t.Helper()
	resp, err := http.ReadResponse(bufio.NewReaderSize(oneByte{conn}, 16), nil)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	return resp
}

type oneByte struct{ net.Conn }

func (o oneByte) Read(p []byte) (int, error) { return o.Conn.Read(p[:1]) }
