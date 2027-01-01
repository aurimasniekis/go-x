package dns

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/netip"
	"slices"
	"strings"
	"time"

	"golang.org/x/net/dns/dnsmessage"
)

// Bounds of what is taken from a resolver.
const (
	// maxUpstreamUDP is the datagram size announced and accepted.
	maxUpstreamUDP = maxUDP
	// maxUpstreamTCP is the largest response accepted over TCP.
	maxUpstreamTCP = 16 * 1024
	// maxRecords bounds the answer section, maxOther each of the other two.
	maxRecords = 128
	maxOther   = 32
	// maxChain is the longest chain of CNAME records followed.
	maxChain = 8
	// maxAddresses is how many addresses of one type are kept.
	maxAddresses = 32
)

const flagTruncated = 0x02 // in the third byte of the header

// exchange asks one resolver once, for at most limit, over UDP and, if the
// answer is truncated, over TCP.
func (f *Forwarder) exchange(
	ctx context.Context, limit time.Duration, resolver netip.AddrPort, q question,
) (result, error) {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()

	query, err := f.query(q)
	if err != nil {
		return result{}, err
	}

	msg, err := exchangeUDP(ctx, resolver, query)
	if err == nil && msg[2]&flagTruncated != 0 {
		msg, err = exchangeTCP(ctx, resolver, query)
	}

	if err != nil {
		// A connection closed because the time was up says so.
		return result{}, errors.Join(ctx.Err(), err)
	}

	return parseAnswer(msg, q)
}

// query builds the message that asks q.
func (f *Forwarder) query(q question) ([]byte, error) {
	id, err := f.messageID()
	if err != nil {
		return nil, err
	}

	name, err := dnsmessage.NewName(q.name + ".")
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidName, err)
	}

	var opt dnsmessage.ResourceHeader
	if err := opt.SetEDNS0(maxUpstreamUDP, dnsmessage.RCodeSuccess, false); err != nil {
		return nil, fmt.Errorf("dns: build query: %w", err)
	}

	m := dnsmessage.Message{
		ID:               id,
		RecursionDesired: true,
		Questions:        []dnsmessage.Question{{Name: name, Type: q.qtype, Class: dnsmessage.ClassINET}},
		Additionals:      []dnsmessage.Resource{{Header: opt, Body: &dnsmessage.OPTResource{}}},
	}

	b, err := m.Pack()
	if err != nil {
		return nil, fmt.Errorf("dns: build query: %w", err)
	}

	return b, nil
}

// messageID reads the ID of a query from the random source.
func (f *Forwarder) messageID() (uint16, error) {
	f.randMu.Lock()
	defer f.randMu.Unlock()

	var id [2]byte
	if _, err := io.ReadFull(f.rand, id[:]); err != nil {
		return 0, fmt.Errorf("dns: message ID: %w", err)
	}

	return binary.BigEndian.Uint16(id[:]), nil
}

// replyTo reports whether msg is a response with the ID and the one question of
// query. The name is compared without case.
func replyTo(msg, query []byte) bool {
	// The question of a query follows the header: a name, its type and class.
	end := headerLen + bytes.IndexByte(query[headerLen:], 0) + 1 + 4
	if len(msg) < end {
		return false
	}

	const response, opcode = 0x80, 0x78

	return bytes.Equal(msg[:2], query[:2]) &&
		msg[2]&response != 0 && msg[2]&opcode == 0 &&
		binary.BigEndian.Uint16(msg[4:]) == 1 &&
		equalLower(msg[headerLen:end-4], query[headerLen:end-4]) &&
		bytes.Equal(msg[end-4:end], query[end-4:end])
}

// equalLower compares two names in wire form of the same length, ignoring the
// case of ASCII letters. Length bytes are below 'A'.
func equalLower(a, b []byte) bool {
	lower := func(c byte) byte {
		if c >= 'A' && c <= 'Z' {
			return c + 'a' - 'A'
		}

		return c
	}

	for i := range a {
		if lower(a[i]) != lower(b[i]) {
			return false
		}
	}

	return true
}

// dial returns a connection to the resolver that ends with ctx. stop must be
// called; it closes the connection.
func dial(ctx context.Context, network string, resolver netip.AddrPort) (net.Conn, func(), error) {
	var d net.Dialer

	c, err := d.DialContext(ctx, network, resolver.String())
	if err != nil {
		return nil, nil, fmt.Errorf("dns: dial resolver: %w", err)
	}

	stop := context.AfterFunc(ctx, func() { _ = c.SetDeadline(time.Unix(1, 0)) })

	return c, func() {
		stop()

		_ = c.Close()
	}, nil
}

// exchangeUDP sends query from a new port and waits for the response to it. The
// socket is connected, so only datagrams from the resolver's address and port
// arrive. Others that do not answer the query are ignored.
func exchangeUDP(ctx context.Context, resolver netip.AddrPort, query []byte) ([]byte, error) {
	c, closeConn, err := dial(ctx, "udp", resolver)
	if err != nil {
		return nil, err
	}
	defer closeConn()

	if _, err := c.Write(query); err != nil {
		return nil, fmt.Errorf("dns: ask resolver: %w", err)
	}

	buf := make([]byte, maxUpstreamUDP+1)

	for {
		n, err := c.Read(buf)
		if err != nil {
			return nil, fmt.Errorf("dns: read from resolver: %w", err)
		}

		if n <= maxUpstreamUDP && replyTo(buf[:n], query) {
			return buf[:n], nil
		}
	}
}

func exchangeTCP(ctx context.Context, resolver netip.AddrPort, query []byte) ([]byte, error) {
	c, closeConn, err := dial(ctx, "tcp", resolver)
	if err != nil {
		return nil, err
	}
	defer closeConn()

	frame := binary.BigEndian.AppendUint16(nil, uint16(min(len(query), math.MaxUint16)))
	if _, err := c.Write(append(frame, query...)); err != nil {
		return nil, fmt.Errorf("dns: ask resolver: %w", err)
	}

	var length [2]byte
	if _, err := io.ReadFull(c, length[:]); err != nil {
		return nil, fmt.Errorf("dns: read from resolver: %w", err)
	}

	n := int(binary.BigEndian.Uint16(length[:]))
	if n < headerLen || n > maxUpstreamTCP {
		return nil, fmt.Errorf("%w: length %d", errBadResponse, n)
	}

	msg := make([]byte, n)
	if _, err := io.ReadFull(c, msg); err != nil {
		return nil, fmt.Errorf("dns: read from resolver: %w", err)
	}

	if !replyTo(msg, query) || msg[2]&flagTruncated != 0 {
		return nil, fmt.Errorf("%w: not a complete response to the query", errBadResponse)
	}

	return msg, nil
}

// answerSection is what the answer records say about a question.
type answerSection struct {
	cnames map[string]cname
	addrs  []ownedAddr
}

type cname struct {
	target string
	ttl    uint32
}

type ownedAddr struct {
	owner string
	addr  netip.Addr
	ttl   uint32
}

// parseAnswer reads the response msg to q, which replyTo has accepted. The
// result's TTL is the one the response gives.
func parseAnswer(msg []byte, q question) (result, error) {
	if binary.BigEndian.Uint16(msg[6:]) > maxRecords ||
		binary.BigEndian.Uint16(msg[8:]) > maxOther ||
		binary.BigEndian.Uint16(msg[10:]) > maxOther {
		return result{}, fmt.Errorf("%w: too many records", errBadResponse)
	}

	var p dnsmessage.Parser

	h, err := p.Start(msg)
	if err == nil {
		err = p.SkipAllQuestions()
	}

	if err != nil {
		return result{}, badResponse(err)
	}

	if h.RCode != dnsmessage.RCodeSuccess && h.RCode != dnsmessage.RCodeNameError {
		return result{}, fmt.Errorf("%w: code %d", errBadResponse, h.RCode)
	}

	section, err := readAnswers(&p, q.qtype)
	if err != nil {
		return result{}, err
	}

	// The chain of names from the one asked to the one with the addresses.
	name := q.name + "."
	ttl := uint32(math.MaxInt32)

	for links := 0; ; links++ {
		next, ok := section.cnames[name]
		if !ok {
			break
		}

		if links == maxChain {
			return result{}, fmt.Errorf("%w: CNAME chain too long", errBadResponse)
		}

		name, ttl = next.target, min(ttl, next.ttl)
	}

	soa, err := readRest(&p, h.RCode, name)
	if err != nil {
		return result{}, err
	}

	res := result{kind: NoData}

	if h.RCode == dnsmessage.RCodeNameError {
		res.kind = NameError
	} else {
		for _, a := range section.addrs {
			if a.owner != name || len(res.addrs) == maxAddresses || slices.Contains(res.addrs, a.addr) {
				continue
			}

			res.kind = Addresses
			res.addrs = append(res.addrs, a.addr)
			ttl = min(ttl, a.ttl)
		}
	}

	if res.kind != Addresses {
		// A server that neither recurses nor speaks for the name, such as one
		// that only refers elsewhere, does not know that there is nothing.
		if !h.RecursionAvailable && !h.Authoritative {
			return result{}, fmt.Errorf("%w: the resolver does not recurse", errBadResponse)
		}

		// Without an SOA record a negative answer is not cached (RFC 2308).
		ttl = min(ttl, soa)
	}

	res.ttl = time.Duration(ttl) * time.Second

	return res, nil
}

func readAnswers(p *dnsmessage.Parser, qtype dnsmessage.Type) (answerSection, error) {
	section := answerSection{cnames: map[string]cname{}}

	for {
		h, err := p.AnswerHeader()
		if errors.Is(err, dnsmessage.ErrSectionDone) {
			return section, nil
		}

		if err != nil {
			return section, badResponse(err)
		}

		owner, ttl := strings.ToLower(h.Name.String()), saneTTL(h.TTL)

		switch {
		case h.Class != dnsmessage.ClassINET:
			err = p.SkipAnswer()
		case h.Type == dnsmessage.TypeCNAME:
			var r dnsmessage.CNAMEResource

			r, err = p.CNAMEResource()
			if err == nil {
				target := strings.ToLower(r.CNAME.String())
				if old, ok := section.cnames[owner]; ok && old.target != target {
					return section, fmt.Errorf("%w: two CNAME records for a name", errBadResponse)
				}

				section.cnames[owner] = cname{target: target, ttl: ttl}
			}
		case h.Type == qtype && qtype == dnsmessage.TypeA:
			var r dnsmessage.AResource

			r, err = p.AResource()
			if err == nil {
				section.addrs = append(section.addrs, ownedAddr{owner, netip.AddrFrom4(r.A), ttl})
			}
		case h.Type == qtype && qtype == dnsmessage.TypeAAAA:
			var r dnsmessage.AAAAResource

			r, err = p.AAAAResource()
			// An IPv4-mapped address is not an IPv6 address to connect to.
			if addr := netip.AddrFrom16(r.AAAA); err == nil && !addr.Is4In6() {
				section.addrs = append(section.addrs, ownedAddr{owner, addr, ttl})
			}
		default:
			err = p.SkipAnswer()
		}

		if err != nil {
			return section, badResponse(err)
		}
	}
}

// readRest reads the authority and additional sections. It returns the time an
// SOA record of a zone above name allows a negative answer to be kept, or 0, and
// refuses an extended response code.
func readRest(p *dnsmessage.Parser, rcode dnsmessage.RCode, name string) (soa uint32, err error) {
	for {
		h, err := p.AuthorityHeader()
		if errors.Is(err, dnsmessage.ErrSectionDone) {
			break
		}

		if err != nil {
			return 0, badResponse(err)
		}

		zone := strings.ToLower(h.Name.String())
		above := zone == "." || zone == name || strings.HasSuffix(name, "."+zone)

		if h.Type != dnsmessage.TypeSOA || h.Class != dnsmessage.ClassINET || !above {
			if err := p.SkipAuthority(); err != nil {
				return 0, badResponse(err)
			}

			continue
		}

		r, err := p.SOAResource()
		if err != nil {
			return 0, badResponse(err)
		}

		soa = min(saneTTL(h.TTL), saneTTL(r.MinTTL))
	}

	for {
		h, err := p.AdditionalHeader()
		if errors.Is(err, dnsmessage.ErrSectionDone) {
			return soa, nil
		}

		if err != nil {
			return 0, badResponse(err)
		}

		if h.Type == dnsmessage.TypeOPT && h.ExtendedRCode(rcode) != rcode {
			return 0, fmt.Errorf("%w: code %d", errBadResponse, h.ExtendedRCode(rcode))
		}

		if err := p.SkipAdditional(); err != nil {
			return 0, badResponse(err)
		}
	}
}

// saneTTL reads a TTL with the highest bit set as zero (RFC 2181).
func saneTTL(ttl uint32) uint32 {
	if ttl > math.MaxInt32 {
		return 0
	}

	return ttl
}

func badResponse(err error) error { return fmt.Errorf("%w: %w", errBadResponse, err) }
