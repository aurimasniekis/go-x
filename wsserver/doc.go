// Package wsserver accepts WebSockets from a signed-in browser and keeps them
// only as long as the sign-in lasts.
//
// A page first asks a normal route, which checks its session, origin and CSRF
// token, for a ticket from Tickets.Issue. It then opens the socket with the
// ticket as an extra subprotocol, and the socket route calls Server.Accept.
// Accept refuses a foreign origin, a bearer token, a missing session, a used
// or foreign ticket and a connection over the limits, and returns a Conn.
//
// A Conn has a Guard that ends it when the session does, pings its peer,
// queues outgoing messages in two priorities and closes within a bounded
// time. Server.Shutdown ends all connections and waits for them.
//
// Server, Tickets, MemoryTicketStore and Conn are safe for concurrent use;
// create them with New, NewTickets, NewMemoryTicketStore and Server.Accept.
// Their zero values are not usable. The zero Guard is refused.
package wsserver
