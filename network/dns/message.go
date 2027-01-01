package dns

import (
	"encoding/binary"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

const (
	headerLen = 12
	// maxQuery is the largest message the server reads.
	maxQuery = 1232
	// minUDP and maxUDP bound the size of a UDP response.
	minUDP = 512
	maxUDP = 1232
	maxTCP = math.MaxUint16
	// maxAnswers is more than fits into maxTCP bytes.
	maxAnswers = 4096
	// rcodeBadVersion is the extended response code for an EDNS version the
	// server does not know.
	rcodeBadVersion = dnsmessage.RCode(16)
)

// request is what the server keeps of a message it will answer.
type request struct {
	id       uint16
	opcode   dnsmessage.OpCode
	rd       bool
	question *dnsmessage.Question // nil if it was not read
	name     string               // normalized; "" if not valid
	edns     bool
	size     int // largest UDP response
	// rcode is not RCodeSuccess if the request is refused as it is.
	rcode   dnsmessage.RCode
	refusal Outcome
}

func (r *request) reject(rcode dnsmessage.RCode, outcome Outcome) {
	r.rcode, r.refusal = rcode, outcome
}

// parseRequest reads a message. It reports false for a message that gets no
// response: too short, too large, or itself a response.
func parseRequest(msg []byte) (request, bool) {
	r := request{size: minUDP}

	if len(msg) < headerLen || len(msg) > maxQuery {
		return r, false
	}

	var p dnsmessage.Parser

	h, err := p.Start(msg)
	if err != nil || h.Response {
		return r, false
	}

	r.id, r.opcode, r.rd = h.ID, h.OpCode, h.RecursionDesired

	if h.OpCode != 0 {
		r.reject(dnsmessage.RCodeNotImplemented, OutcomeInvalid)

		return r, true
	}

	questions := binary.BigEndian.Uint16(msg[4:])
	answers := binary.BigEndian.Uint16(msg[6:])
	authorities := binary.BigEndian.Uint16(msg[8:])

	if questions != 1 || answers != 0 || authorities != 0 {
		r.reject(dnsmessage.RCodeFormatError, OutcomeInvalid)

		return r, true
	}

	q, err := p.Question()
	if err != nil {
		r.reject(dnsmessage.RCodeFormatError, OutcomeInvalid)

		return r, true
	}

	version, ok := r.readRest(&p)
	if !ok || !endsAt(msg, int(binary.BigEndian.Uint16(msg[10:]))) {
		r.edns = false
		r.reject(dnsmessage.RCodeFormatError, OutcomeInvalid)

		return r, true
	}

	r.question = &q

	raw := q.Name.String()
	name, ok := normalizeName(raw[:len(raw)-1])

	if ok {
		r.name = name
	}

	switch {
	case version != 0:
		r.reject(rcodeBadVersion, OutcomeInvalid)
	case q.Class != dnsmessage.ClassINET, !ok, !servedName(name):
		r.reject(dnsmessage.RCodeRefused, OutcomeRefused)
	}

	return r, true
}

// readRest reads past the question and takes the EDNS values from the OPT
// record, if there is one. It reports false if the rest is malformed or has more
// than one OPT record.
func (r *request) readRest(p *dnsmessage.Parser) (version byte, ok bool) {
	// parseRequest has checked that there are no answers and authorities.
	if p.SkipAllQuestions() != nil || p.SkipAllAnswers() != nil || p.SkipAllAuthorities() != nil {
		return 0, false
	}

	for {
		h, err := p.AdditionalHeader()
		if errors.Is(err, dnsmessage.ErrSectionDone) {
			return version, true
		}

		if err != nil {
			return 0, false
		}

		if h.Type == dnsmessage.TypeOPT {
			if r.edns || h.Name.String() != "." {
				return 0, false
			}

			r.edns = true
			r.size = min(max(int(h.Class), minUDP), maxUDP)
			version = byte(h.TTL >> 16)
		}

		if p.SkipAdditional() != nil {
			return 0, false
		}
	}
}

// endsAt reports whether the question and the additional records of msg, which
// the parser has accepted, end at its last byte.
func endsAt(msg []byte, additionals int) bool {
	off := headerLen
	skipName := func() {
		for off < len(msg) {
			switch c := int(msg[off]); {
			case c == 0:
				off++

				return
			case c&0xC0 == 0xC0:
				off += 2

				return
			default:
				off += 1 + c
			}
		}
	}

	skipName()

	off += 4 // type and class

	for range additionals {
		skipName()

		// Type, class, TTL and the length of the data come before the data.
		if off+10 > len(msg) {
			return false
		}

		off += 10 + int(binary.BigEndian.Uint16(msg[off+8:]))
	}

	return off == len(msg)
}

// response builds the reply to r with the given records. A reply larger than
// limit is sent without records and marked truncated.
func (r *request) response(rcode dnsmessage.RCode, addrs []netip.Addr, ttl uint32, limit int) (msg []byte, truncated bool, err error) {
	msg, err = r.build(rcode, addrs, ttl, false)
	if err != nil || len(msg) <= limit {
		return msg, false, err
	}

	if limit == maxTCP {
		return nil, false, ErrAnswerTooLarge
	}

	msg, err = r.build(rcode, nil, 0, true)

	return msg, true, err
}

func (r *request) build(rcode dnsmessage.RCode, addrs []netip.Addr, ttl uint32, truncated bool) ([]byte, error) {
	served := r.opcode == 0 && (rcode == dnsmessage.RCodeSuccess || rcode == dnsmessage.RCodeNameError)
	b := dnsmessage.NewBuilder(make([]byte, 0, minUDP), dnsmessage.Header{
		ID:                 r.id,
		Response:           true,
		OpCode:             r.opcode,
		Authoritative:      served,
		Truncated:          truncated,
		RecursionDesired:   r.rd,
		RecursionAvailable: true,
		RCode:              rcode & 0xF,
	})
	b.EnableCompression()

	if r.question != nil {
		if err := b.StartQuestions(); err != nil {
			return nil, buildError(err)
		}

		if err := b.Question(*r.question); err != nil {
			return nil, buildError(err)
		}
	}

	if len(addrs) > 0 {
		if err := b.StartAnswers(); err != nil {
			return nil, buildError(err)
		}

		h := dnsmessage.ResourceHeader{Name: r.question.Name, Class: dnsmessage.ClassINET, TTL: ttl}

		for _, a := range addrs {
			var err error
			if a.Is4() {
				err = b.AResource(h, dnsmessage.AResource{A: a.As4()})
			} else {
				err = b.AAAAResource(h, dnsmessage.AAAAResource{AAAA: a.As16()})
			}

			if err != nil {
				return nil, buildError(err)
			}
		}
	}

	if r.edns {
		var h dnsmessage.ResourceHeader
		if err := h.SetEDNS0(maxUDP, rcode, false); err != nil {
			return nil, buildError(err)
		}

		if err := b.StartAdditionals(); err != nil {
			return nil, buildError(err)
		}

		if err := b.OPTResource(h, dnsmessage.OPTResource{}); err != nil {
			return nil, buildError(err)
		}
	}

	msg, err := b.Finish()
	if err != nil {
		return nil, buildError(err)
	}

	return msg, nil
}

func buildError(err error) error { return fmt.Errorf("dns: build response: %w", err) }

// records returns the addresses of a that answer a question of type t.
func (a Answer) records(t dnsmessage.Type) ([]netip.Addr, error) {
	if t != dnsmessage.TypeA && t != dnsmessage.TypeAAAA {
		return nil, nil
	}

	var out []netip.Addr

	for _, addr := range a.Addrs {
		addr = addr.Unmap().WithZone("")
		if !addr.IsValid() || addr.Is4() != (t == dnsmessage.TypeA) {
			continue
		}

		if len(out) == maxAnswers {
			return nil, ErrAnswerTooLarge
		}

		out = append(out, addr)
	}

	return out, nil
}

func (a Answer) ttlSeconds() uint32 {
	ttl := a.TTL
	if ttl == 0 {
		ttl = DefaultTTL
	}

	if ttl < 0 {
		return 0
	}

	seconds := ttl / time.Second
	if ttl%time.Second != 0 {
		seconds++
	}

	return uint32(min(int64(seconds), math.MaxInt32))
}
