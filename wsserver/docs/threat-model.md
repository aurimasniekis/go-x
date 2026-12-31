---
title: Threat model
weight: 60
summary: "What wsserver defends against, how, and what it leaves to the application."
---

| Threat | Defense |
| ------ | ------- |
| Another site opens a socket with the user's cookie | Exact origin match, plus a ticket that only a same-origin page with a CSRF token can fetch |
| An `http://` page or a sibling subdomain | Scheme, host and port are all compared |
| An API token used for an interactive session | A bearer token is refused, a session ID is required |
| A ticket leaks through a URL, access log or history | It travels in a header, is removed from the request, is never echoed and is redacted when printed |
| A ticket is replayed | Atomic take, one winner |
| A ticket is stolen and used elsewhere | Bound to user, session and resource, useless without the cookie, used up by a wrong try, 30 seconds |
| A ticket for one resource is used on another | The resource comes from the route, not from the client |
| The ticket store leaks | It holds digests only |
| Guessing or timing | 256 random bits, lookup by digest, constant-time subject check, one error for all causes |
| A flood of tickets | 16 per session and 10,000 in total; issuing needs a sign-in |
| A flood of connections | 1000 in total and 20 per user, the place reserved before any store access |
| A sign-out leaves a socket open | A signal, a check every minute, fail closed, queue dropped, input refused at once |
| A sign-out between the check and the upgrade | The watch exists before the first check, so its signal is pending |
| An open socket keeps a session alive | `Validate` records no use |
| A huge message | 32 KiB read limit |
| A client that stops reading | Bounded queues, write timeout |
| A dead peer | Ping timeout |
| A fast sender | One message handed over at a time, TCP backpressure |
| A peer that never answers the close frame | Close timeout, then the connection is cut |
| A handler that panics or forgets `Close` | The connection ends with the request's context |
| Secrets inferred from compressed sizes | Compression is off |
| Log injection through `Origin` or a close reason | Structured attributes and a length limit; the close reason is not logged |

## Left to the application

- **Permissions.** Authorize the resource on the ticket route, on the socket
  route and, if access can be taken away, in the guard's check.
- **Rate limits** on the ticket route, and limits on unauthenticated
  connections at the server or proxy.
- **Script injection** in the application's own pages, which can fetch tickets
  as the page itself does.
- **Message contents** are untrusted input.
