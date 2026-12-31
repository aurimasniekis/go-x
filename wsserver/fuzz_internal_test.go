package wsserver

import (
	"net/http"
	"strings"
	"testing"
)

func FuzzTakeTickets(f *testing.F) {
	f.Add("terminal.v1, ticket.abc", "")
	f.Add(" TICKET.abc ,,", "chat,ticket.x")
	f.Fuzz(func(t *testing.T, first, second string) {
		h := http.Header{protocolHeader: {first, second}}
		takeTickets(h)
		for _, v := range h.Values(protocolHeader) {
			for p := range strings.SplitSeq(v, ",") {
				if isTicket(strings.TrimSpace(p)) {
					t.Fatalf("a ticket survives in %q", v)
				}
			}
		}
	})
}

func FuzzTicketShape(f *testing.F) {
	f.Add("ticket." + strings.Repeat("A", ticketEncoded))
	f.Add("ticket.")
	f.Fuzz(func(t *testing.T, s string) {
		if wellFormed(s) && (!isTicket(s) || len(s) != len(ticketPrefix)+ticketEncoded) {
			t.Fatalf("%q is taken for a ticket", s)
		}
	})
}
