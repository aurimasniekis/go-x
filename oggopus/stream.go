package oggopus

import (
	"bytes"
	"fmt"
)

// stream is the Opus logical stream of an Ogg file.
type stream struct {
	head    opusHead
	packets [][]byte // audio packets, headers excluded; alias the input
	// last is the granule position of the last page that has one, or -1.
	last int64
}

// parseStream reads the first Opus logical stream of data. Other streams
// are skipped and parsing stops at the Opus stream's last page.
func parseStream(data []byte) (*stream, error) {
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
				s.packets = append(s.packets, p)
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
