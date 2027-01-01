package relay_test

import (
	"io"
	"testing"

	"github.com/aurimasniekis/go-x/network/relay"
)

func benchmarkPath(b *testing.B) (*relay.Listener, *workloadRelay) {
	b.Helper()
	server, client := pki(b)
	gw := startGateway(b, "127.0.0.1:0", server)
	return gw.l, startRelay(b, relay.ClientConfig{Ports: []uint16{443}, Gateway: gw.addr, TLS: client})
}

// BenchmarkOpenStream measures a connection through both sides: the TLS
// handshake, the frame, the reply and one byte.
func BenchmarkOpenStream(b *testing.B) {
	l, r := benchmarkPath(b)
	buf := make([]byte, 1)
	for b.Loop() {
		w := dial(b, r.tcp[443])
		c := accept(b, l.Service(relay.TCP))
		write(b, c, "x")
		if _, err := io.ReadFull(w, buf); err != nil {
			b.Fatal(err)
		}
		_ = w.Close()
		_ = c.Close()
	}
}

func BenchmarkThroughput(b *testing.B) {
	l, r := benchmarkPath(b)
	w := dial(b, r.tcp[443])
	c := accept(b, l.Service(relay.TCP))
	out, in := make([]byte, 32*1024), make([]byte, 32*1024)
	b.SetBytes(int64(len(out)))
	for b.Loop() {
		if _, err := w.Write(out); err != nil {
			b.Fatal(err)
		}
		if _, err := io.ReadFull(c, in); err != nil {
			b.Fatal(err)
		}
	}
}
