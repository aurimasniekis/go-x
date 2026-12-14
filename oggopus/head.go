package oggopus

import (
	"encoding/binary"
	"fmt"
)

// vendor is written into the OpusTags header.
const vendor = "go-x oggopus"

// opusHead is the decoded identification header (RFC 7845 section 5.1).
type opusHead struct {
	channels  int
	preSkip   int // in 48 kHz samples
	inputRate uint32
	gainQ8    int // output gain in Q7.8 dB
}

// parseHead decodes an OpusHead packet.
func parseHead(p []byte) (opusHead, error) {
	var h opusHead
	if len(p) < 19 || string(p[:8]) != "OpusHead" {
		return h, fmt.Errorf("%w: bad OpusHead", ErrInvalidOgg)
	}
	if p[8]>>4 != 0 {
		return h, fmt.Errorf("%w: OpusHead version %d", ErrUnsupported, p[8])
	}
	h.channels = int(p[9])
	h.preSkip = int(binary.LittleEndian.Uint16(p[10:]))
	h.inputRate = binary.LittleEndian.Uint32(p[12:])
	h.gainQ8 = int(int16(binary.LittleEndian.Uint16(p[16:])))
	if h.channels == 0 {
		return h, fmt.Errorf("%w: zero channels", ErrInvalidOgg)
	}
	if p[18] != 0 || h.channels > 2 {
		return h, fmt.Errorf("%w: channel mapping family %d with %d channels", ErrUnsupported, p[18], h.channels)
	}
	return h, nil
}

// appendHead appends a mono OpusHead packet.
func appendHead(dst []byte, preSkip int, inputRate int) []byte {
	dst = append(dst, "OpusHead"...)
	dst = append(dst, 1, 1) // version, channels
	dst = binary.LittleEndian.AppendUint16(dst, uint16(preSkip))
	dst = binary.LittleEndian.AppendUint32(dst, uint32(inputRate))
	dst = binary.LittleEndian.AppendUint16(dst, 0) // output gain
	return append(dst, 0)                          // channel mapping family 0
}

// appendTags appends an OpusTags packet with no user comments.
func appendTags(dst []byte) []byte {
	dst = append(dst, "OpusTags"...)
	dst = binary.LittleEndian.AppendUint32(dst, uint32(len(vendor)))
	dst = append(dst, vendor...)
	return binary.LittleEndian.AppendUint32(dst, 0)
}

// packetSamples48 returns the number of 48 kHz samples an Opus packet
// decodes to, from its table of contents (RFC 6716 section 3), or 0 when
// the packet is malformed.
func packetSamples48(p []byte) int {
	if len(p) == 0 {
		return 0
	}
	cfg := int(p[0] >> 3)
	var frame int // in 48 kHz samples
	switch {
	case cfg < 12: // SILK: 10, 20, 40, 60 ms
		frame = [4]int{480, 960, 1920, 2880}[cfg%4]
	case cfg < 16: // hybrid: 10, 20 ms
		frame = [2]int{480, 960}[cfg%2]
	default: // CELT: 2.5, 5, 10, 20 ms
		frame = [4]int{120, 240, 480, 960}[cfg%4]
	}
	switch p[0] & 3 {
	case 0:
		return frame
	case 1, 2:
		return 2 * frame
	}
	if len(p) < 2 {
		return 0
	}
	return int(p[1]&0x3F) * frame
}
