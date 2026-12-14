package oggopus

import (
	"encoding/binary"
	"fmt"
)

// Ogg page header flags (RFC 3533 section 6).
const (
	flagContinued = 0x01
	flagBOS       = 0x02
	flagEOS       = 0x04
)

const (
	pageHeaderLen = 27
	maxSegments   = 255
	// maxPacketLen bounds a reassembled packet. Opus packets are at most
	// about 61 KB, so anything bigger is hostile or corrupt.
	maxPacketLen = 1 << 20
)

// crcTable is the Ogg CRC-32 table: polynomial 0x04C11DB7, not reflected.
//
//nolint:gochecknoglobals // constant lookup table, built once
var crcTable = func() (t [256]uint32) {
	for i := range t {
		r := uint32(i) << 24
		for range 8 {
			if r&0x80000000 != 0 {
				r = r<<1 ^ 0x04C11DB7
			} else {
				r <<= 1
			}
		}
		t[i] = r
	}
	return t
}()

// oggCRC computes the Ogg page checksum: initial value 0, no final XOR.
func oggCRC(b []byte) uint32 {
	var crc uint32
	for _, c := range b {
		crc = crc<<8 ^ crcTable[byte(crc>>24)^c]
	}
	return crc
}

// appendPage appends one Ogg page holding whole packets. The caller keeps
// the packets' total segment count at or below 255.
func appendPage(dst []byte, flags byte, granule int64, serial, seq uint32, packets [][]byte) []byte {
	start := len(dst)
	dst = append(dst, 'O', 'g', 'g', 'S', 0, flags)
	dst = binary.LittleEndian.AppendUint64(dst, uint64(granule))
	dst = binary.LittleEndian.AppendUint32(dst, serial)
	dst = binary.LittleEndian.AppendUint32(dst, seq)
	dst = append(dst, 0, 0, 0, 0, 0) // CRC and segment count, filled in below
	nseg := 0
	for _, p := range packets {
		for n := len(p); ; n -= 255 {
			if n >= 255 {
				dst = append(dst, 255)
				nseg++
				continue
			}
			dst = append(dst, byte(n))
			nseg++
			break
		}
	}
	dst[start+26] = byte(nseg)
	for _, p := range packets {
		dst = append(dst, p...)
	}
	binary.LittleEndian.PutUint32(dst[start+22:], oggCRC(dst[start:]))
	return dst
}

// segmentsFor returns how many lacing values a packet of n bytes needs.
func segmentsFor(n int) int { return n/255 + 1 }

// page is one parsed Ogg page. Its slices alias the input.
type page struct {
	flags   byte
	granule int64
	serial  uint32
	seq     uint32
	lacing  []byte
	body    []byte
}

// parsePage reads the page at the start of b and returns it with its total
// length. It checks the capture pattern, version, length and CRC.
func parsePage(b []byte) (page, int, error) {
	var pg page
	if len(b) < pageHeaderLen {
		return pg, 0, fmt.Errorf("%w: truncated page header", ErrInvalidOgg)
	}
	if string(b[:4]) != "OggS" {
		return pg, 0, fmt.Errorf("%w: missing OggS capture pattern", ErrInvalidOgg)
	}
	if b[4] != 0 {
		return pg, 0, fmt.Errorf("%w: unsupported page version %d", ErrInvalidOgg, b[4])
	}
	nseg := int(b[26])
	hdr := pageHeaderLen + nseg
	if len(b) < hdr {
		return pg, 0, fmt.Errorf("%w: truncated segment table", ErrInvalidOgg)
	}
	lacing := b[pageHeaderLen:hdr]
	bodyLen := 0
	for _, l := range lacing {
		bodyLen += int(l)
	}
	if len(b) < hdr+bodyLen {
		return pg, 0, fmt.Errorf("%w: truncated page body", ErrInvalidOgg)
	}
	total := hdr + bodyLen
	want := binary.LittleEndian.Uint32(b[22:])
	// The CRC covers the page with its own field zeroed.
	var crc uint32
	for i, c := range b[:total] {
		if i >= 22 && i < 26 {
			c = 0
		}
		crc = crc<<8 ^ crcTable[byte(crc>>24)^c]
	}
	if crc != want {
		return pg, 0, fmt.Errorf("%w: page checksum mismatch", ErrInvalidOgg)
	}
	pg = page{
		flags:   b[5],
		granule: int64(binary.LittleEndian.Uint64(b[6:])),
		serial:  binary.LittleEndian.Uint32(b[14:]),
		seq:     binary.LittleEndian.Uint32(b[18:]),
		lacing:  lacing,
		body:    b[hdr:total],
	}
	return pg, total, nil
}

// assembler joins the segments of one logical stream into packets.
type assembler struct {
	pending []byte
	out     [][]byte // reused result slice; valid until the next add
	partial bool     // pending holds the start of a packet continued on the next page
}

// add feeds one page of the stream and returns the packets it completes, without empty ones. The returned slice is only valid until the next call.
func (a *assembler) add(pg page) ([][]byte, error) {
	continued := pg.flags&flagContinued != 0
	dropping := false
	switch {
	case !continued && a.partial:
		a.pending, a.partial = a.pending[:0], false // the continuation was lost
	case continued && !a.partial:
		dropping = true // continues a packet we never saw
	}
	out := a.out[:0]
	body := pg.body
	for _, l := range pg.lacing {
		seg := body[:l]
		body = body[l:]
		if dropping {
			if l < 255 {
				dropping = false
			}
			continue
		}
		if !a.partial && l < 255 {
			if l > 0 { // an empty packet carries nothing
				out = append(out, seg) // whole packet inside the page
			}
			continue
		}
		if len(a.pending)+len(seg) > maxPacketLen {
			return nil, fmt.Errorf("%w: packet larger than %d bytes", ErrInvalidOgg, maxPacketLen)
		}
		a.pending = append(a.pending, seg...)
		a.partial = true
		if l < 255 {
			out = append(out, append([]byte(nil), a.pending...))
			a.pending, a.partial = a.pending[:0], false
		}
	}
	a.out = out
	return out, nil
}
