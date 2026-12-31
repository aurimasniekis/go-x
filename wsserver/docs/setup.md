---
title: Setting up
weight: 10
summary: "The ticket route and the socket route, middleware order, the browser code with reconnects, and reverse proxy settings."
---

A socket needs two routes under the same sign-in.

| Route | Method | Checks before it | Does |
| ----- | ------ | ---------------- | ---- |
| ticket | POST | session, origin, CSRF, permission on the resource | `Tickets.Issue`, answers with `Cache-Control: no-store` |
| socket | GET | session, permission on the resource | `Server.Accept` |

Both build the same `Subject`: the user and public session ID from the
authenticated session, and the resource from the route. Nothing in it may
come from the client's ticket or message.

## Middleware order

Put rate limiting and authentication outside the handler that calls
`Accept`. Response writer wrappers work when they implement
`http.Hijacker` or `Unwrap`. Do not put a middleware with a response deadline
or a buffering writer, such as `http.TimeoutHandler`, around the socket route.

`Accept` removes the ticket from `r.Header`, but middleware that runs before
it still sees the original header: do not log request headers there.

## The page

```js
let delay = 1000;

async function connect() {
  let ticket;
  try {
    const res = await fetch("/terminal/42/ticket", {
      method: "POST",
      headers: { "X-CSRF-Token": csrfToken },
    });
    if (res.status === 401) return signIn();
    if (!res.ok) return retry();
    ({ ticket } = await res.json());
  } catch {
    return retry(); // offline, or the server is restarting
  }

  const socket = new WebSocket(
    "wss://" + location.host + "/terminal/42/socket",
    ["terminal.v1", ticket],
  );
  socket.binaryType = "arraybuffer";
  socket.onopen = () => { delay = 1000; };
  socket.onmessage = (e) => show(e.data);
  socket.onclose = (e) => {
    if (e.code === 1000) return;      // finished
    if (e.code === 1008) return signIn(); // session ended
    retry();                          // with a new ticket
  };
}

function retry() {
  setTimeout(connect, delay);
  delay = Math.min(delay * 2, 30000);
}
```

`retry` doubles the delay up to 30 seconds, and a successful connection
resets it.

A page cannot read why a handshake was refused: it sees close code 1006.
Fetch a new ticket, and let that request's 401 decide about signing in. A
ticket is never reused.

## Reverse proxy

- Pass `Upgrade` and `Connection` through and speak HTTP/1.1 to the server.
  An HTTP/2 upgrade request is refused.
- Keep the idle timeout above 30 seconds, the ping interval.
- Do not log `Sec-WebSocket-Protocol`.
- Pass `Origin` through unchanged. It is compared with the public URL given to
  `New`, not with `Host`. A refused origin is logged, which is the usual
  sign of a wrong public URL.

For local development, `WithLoopbackAlias` treats `localhost` and loopback
addresses as the same host.
