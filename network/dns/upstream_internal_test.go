package dns

import (
	"testing"

	"golang.org/x/net/dns/dnsmessage"
)

// answerSeed is a query and a response with a CNAME chain, an address and an
// OPT record.
func answerSeed(tb testing.TB) (query, answer []byte) {
	tb.Helper()

	f := &Forwarder{rand: zeroes{}}

	query, err := f.query(question{name: "api.example.test", qtype: dnsmessage.TypeA})
	if err != nil {
		tb.Fatal(err)
	}

	var m dnsmessage.Message
	if err := m.Unpack(query); err != nil {
		tb.Fatal(err)
	}

	m.Response, m.RecursionAvailable = true, true
	target := dnsmessage.MustNewName("a.example.test.")
	m.Answers = []dnsmessage.Resource{
		{
			Header: dnsmessage.ResourceHeader{Name: m.Questions[0].Name, Class: dnsmessage.ClassINET, TTL: 60},
			Body:   &dnsmessage.CNAMEResource{CNAME: target},
		},
		{
			Header: dnsmessage.ResourceHeader{Name: target, Class: dnsmessage.ClassINET, TTL: 60},
			Body:   &dnsmessage.AResource{A: [4]byte{192, 0, 2, 1}},
		},
	}

	answer, err = m.Pack()
	if err != nil {
		tb.Fatal(err)
	}

	return query, answer
}

type zeroes struct{}

func (zeroes) Read(b []byte) (int, error) {
	clear(b)

	return len(b), nil
}

// FuzzAnswer feeds a resolver's message to what reads it.
func FuzzAnswer(f *testing.F) {
	query, answer := answerSeed(f)
	f.Add(answer)
	f.Add(query)

	f.Fuzz(func(t *testing.T, msg []byte) {
		if len(msg) < headerLen || !replyTo(msg, query) {
			return
		}

		res, err := parseAnswer(msg, question{name: "api.example.test", qtype: dnsmessage.TypeA})
		if err != nil {
			return
		}

		if len(res.addrs) > maxAddresses || res.ttl < 0 || (res.kind == Addresses) != (len(res.addrs) > 0) {
			t.Fatalf("result %+v", res)
		}

		for _, a := range res.addrs {
			if !a.Is4() {
				t.Fatalf("address %v for an A question", a)
			}
		}
	})
}

func BenchmarkParseAnswer(b *testing.B) {
	_, answer := answerSeed(b)
	q := question{name: "api.example.test", qtype: dnsmessage.TypeA}

	for b.Loop() {
		if _, err := parseAnswer(answer, q); err != nil {
			b.Fatal(err)
		}
	}
}
