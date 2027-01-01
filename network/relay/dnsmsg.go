package relay

import (
	"encoding/binary"
	"slices"
)

// The few parts of a DNS message (RFC 1035, 4.1) the UDP side needs.

const (
	dnsHeader = 12
	typeOPT   = 41

	// minUDPAnswer is what every client accepts, maxUDPAnswer what is sent at
	// most, whatever the client announced.
	minUDPAnswer = 512
	maxUDPAnswer = 1232

	flagResponse   = 0x80 // in byte 2
	flagTruncated  = 0x02 // in byte 2
	flagOpcodeRD   = 0x79 // opcode and recursion desired, in byte 2
	flagAvailable  = 0x80 // recursion available, in byte 3
	rcodeSERVFAIL  = 2
	maxLabelLength = 63
	maxNameLength  = 255 // on the wire, RFC 1035, 2.3.4
)

// skipName returns the offset after the name at off.
func skipName(m []byte, off int) (int, bool) {
	start := off
	for off < len(m) && off-start < maxNameLength {
		switch n := int(m[off]); {
		case n == 0:
			return off + 1, true
		case n&0xc0 == 0xc0:
			return off + 2, off+2 <= len(m)
		case n > maxLabelLength:
			return 0, false
		default:
			off += 1 + n
		}
	}
	return 0, false
}

// questionEnd returns the offset after the only question of m.
func questionEnd(m []byte) (int, bool) {
	if len(m) < dnsHeader || binary.BigEndian.Uint16(m[4:]) != 1 {
		return 0, false
	}
	off, ok := skipName(m, dnsHeader)
	if !ok || off+4 > len(m) {
		return 0, false
	}
	return off + 4, true
}

// udpLimit is the size of the largest answer to send for the query: what its
// OPT record announces (RFC 6891), between 512 and 1232.
func udpLimit(m []byte) int {
	off, ok := questionEnd(m)
	if !ok {
		return minUDPAnswer
	}
	records := 0
	for i := 6; i < dnsHeader; i += 2 {
		records += int(binary.BigEndian.Uint16(m[i:]))
	}
	for range records {
		if off, ok = skipName(m, off); !ok || off+10 > len(m) {
			break
		}
		if binary.BigEndian.Uint16(m[off:]) == typeOPT {
			return min(max(int(binary.BigEndian.Uint16(m[off+2:])), minUDPAnswer), maxUDPAnswer)
		}
		off += 10 + int(binary.BigEndian.Uint16(m[off+8:]))
	}
	return minUDPAnswer
}

// onlyQuestion returns the header of m, at least 12 bytes long, and its
// question if it has exactly one, with all other records removed.
func onlyQuestion(m []byte) []byte {
	end, ok := questionEnd(m)
	if !ok {
		end = dnsHeader
	}
	out := slices.Clone(m[:end])
	clear(out[4:dnsHeader])
	if ok {
		out[5] = 1
	}
	return out
}

// truncated turns an answer that is too large for UDP into one that tells the
// client to ask again over TCP.
func truncated(answer []byte) []byte {
	out := onlyQuestion(answer)
	out[2] |= flagTruncated
	return out
}

// serverFailure is the SERVFAIL answer to a query of at least 12 bytes.
func serverFailure(query []byte) []byte {
	out := onlyQuestion(query)
	out[2] = flagResponse | out[2]&flagOpcodeRD
	out[3] = flagAvailable | rcodeSERVFAIL
	return out
}
