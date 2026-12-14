package oggopus

import (
	"bytes"
	"fmt"
)

// stream is the Opus logical stream of an Ogg file.
type stream struct {
	head    opusHead
	packets [][]byte // audio packets, headers excluded; alias the input; nil when not kept
	// count is the number of audio packets and samples the 48 kHz samples
	// their table-of-contents bytes announce, whether or not they are kept.
	count   int
	samples int64
	// last is the granule position of the last page that has one, or -1.
	last int64
}

// parseStream reads the first Opus logical stream of data. Other streams
// are skipped and parsing stops at the Opus stream's last page.
//
// When keep is set the audio packets are collected and their announced
// duration is checked against maxSamples (48 kHz samples) as parsing goes,
// so a file cannot make the parser allocate more than the limit allows;
// empty packets are dropped and a packet that announces no audio is
// malformed. Without keep the packets are only counted.
func parseStream(data []byte, keep bool, maxSamples int64) (*stream, error) {
	var (
		s       *stream
		serial  uint32
		asm     assembler
		npacket int
	)
	for off := 0; off < len(data); {
		pg, n, err := parsePage(data[off:])
		if err != nil {
			return nil, err
		}
		off += n
		if s == nil {
			if pg.flags&flagBOS == 0 || !bytes.HasPrefix(pg.body, []byte("OpusHead")) {
				continue
			}
			serial = pg.serial
			s = &stream{last: -1}
		} else if pg.serial != serial {
			continue
		}
		pkts, err := asm.add(pg)
		if err != nil {
			return nil, err
		}
		for _, p := range pkts {
			switch npacket {
			case 0:
				if s.head, err = parseHead(p); err != nil {
					return nil, err
				}
			case 1:
				if !bytes.HasPrefix(p, []byte("OpusTags")) {
					return nil, fmt.Errorf("%w: missing OpusTags", ErrInvalidOgg)
				}
			default:
				if len(p) == 0 {
					break // carries nothing and decodes to nothing
				}
				n := int64(packetSamples48(p))
				if keep && n == 0 {
					return nil, fmt.Errorf("%w: malformed packet %d", ErrInvalidOgg, s.count)
				}
				s.samples += n
				if keep {
					if s.samples > maxSamples {
						return nil, ErrTooLong
					}
					s.packets = append(s.packets, p)
				}
				s.count++
			}
			npacket++
		}
		if pg.granule >= 0 && npacket > 2 { // header pages carry granule 0
			s.last = pg.granule
		}
		if pg.flags&flagEOS != 0 {
			break
		}
	}
	if s == nil {
		return nil, ErrNotOpus
	}
	if npacket < 2 {
		return nil, fmt.Errorf("%w: missing OpusTags", ErrInvalidOgg)
	}
	return s, nil
}
