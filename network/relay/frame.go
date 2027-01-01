package relay

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/netip"
)

const (
	frameVersion = 1
	maxFrame     = 4096

	// frameFixed is what follows the length apart from address and token:
	// version, service, address length and port.
	frameFixed = 5

	replyRefused  = 0
	replyAccepted = 1
)

// MaxTokenLength is the longest token a stream can carry, in bytes.
const MaxTokenLength = maxFrame - 2 - frameFixed - 16

// errFrame marks a frame the listener does not understand. Its messages never
// contain bytes of the frame, which holds the token.
var errFrame = errors.New("relay: bad frame")

type frame struct {
	service Service
	local   netip.AddrPort
	token   string
}

// appendFrame appends the encoded frame to b.
func appendFrame(b []byte, f frame) ([]byte, error) {
	addr := f.local.Addr().Unmap().WithZone("")
	if !addr.IsValid() || f.local.Port() == 0 {
		return nil, fmt.Errorf("%w: no local address", errFrame)
	}
	if len(f.token) == 0 || len(f.token) > MaxTokenLength {
		return nil, fmt.Errorf("%w: token of %d bytes", errFrame, len(f.token))
	}
	ip := addr.AsSlice()
	b = binary.BigEndian.AppendUint16(b, uint16(frameFixed+len(ip)+len(f.token)))
	b = append(b, frameVersion, byte(f.service), byte(len(ip)))
	b = append(b, ip...)
	b = binary.BigEndian.AppendUint16(b, f.local.Port())
	return append(b, f.token...), nil
}

// readFrame reads one frame and not a byte more. It does not judge the service.
func readFrame(r io.Reader) (frame, error) {
	var head [2]byte
	if _, err := io.ReadFull(r, head[:]); err != nil {
		return frame{}, fmt.Errorf("relay: read frame: %w", err)
	}
	n := int(binary.BigEndian.Uint16(head[:]))
	if n < frameFixed || n > maxFrame-len(head) {
		return frame{}, fmt.Errorf("%w: length %d", errFrame, n)
	}
	b := make([]byte, n)
	if _, err := io.ReadFull(r, b); err != nil {
		return frame{}, fmt.Errorf("relay: read frame: %w", err)
	}
	if b[0] != frameVersion {
		return frame{}, fmt.Errorf("%w: version %d", errFrame, b[0])
	}
	f := frame{service: Service(b[1])}
	al := int(b[2])
	if (al != 4 && al != 16) || n < frameFixed+al+1 {
		return frame{}, fmt.Errorf("%w: address length %d", errFrame, al)
	}
	addr, _ := netip.AddrFromSlice(b[3 : 3+al])
	port := binary.BigEndian.Uint16(b[3+al:])
	if port == 0 {
		return frame{}, fmt.Errorf("%w: port 0", errFrame)
	}
	f.local = netip.AddrPortFrom(addr.Unmap(), port)
	f.token = string(b[3+al+2:])
	return f, nil
}
