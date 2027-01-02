---
title: A workload without a network
weight: 30
summary: "Relay on the loopback, a Unix socket as the way out, and the pipe role at its other end."
---

A workload's network namespace can have no interface but the loopback. The
relay role then listens on `127.0.0.1` in that namespace, and reaches the
gateway through a Unix socket. At the other end of the socket the `pipe` role
copies the bytes to the gateway.

```text
workload, relay       one namespace, loopback only; the relay holds the token
        | Unix socket in a directory that only relay and pipe mount
pipe                  has the network; copies bytes, has no token
        | TLS from the relay to the gateway
gateway
```

The pipe sees only the TLS between relay and gateway: the relay still verifies
the gateway by name, and the token travels inside that TLS. Whoever arranges the
namespaces and the mounts is the platform; this module does not.

## The two documents

`relay.json`, beside `gateway.pem` and `token`:

```json
{
  "protocol": 1,
  "listen": "127.0.0.1",
  "ports": [80, 443, 3128],
  "dns": true,
  "gateway": "gateway.example.com:7443",
  "gateway_socket": "/run/pipe/gateway.sock"
}
```

`pipe.json`:

```json
{
  "protocol": 1,
  "socket": "/run/pipe/gateway.sock",
  "address": "gateway.example.com:7443"
}
```

Write them with `bootstrap.RelayConfig.Marshal` and
`bootstrap.PipeConfig.Marshal`. With a socket, `gateway` is not dialed: it says
which name to verify, unless `server_name` does. It still may not be the relay's
own listen address and port.

## What the platform has to provide

- **The directory of the socket** belongs to the user the pipe runs as, with no
  permission for group and others, such as mode 0700. The pipe refuses any
  other. A new volume often belongs to root: give it to that user first.
- **The relay runs as the same user**: the socket has mode 0600. It needs the
  directory only to connect, so a read-only mount is enough.
- **The workload does not mount the directory.**
- **Low ports.** The relay listens on 53 (UDP and TCP), 80 and 443. Without a
  capability that needs `net.ipv4.ip_unprivileged_port_start=0` in the
  namespace.
- **Order.** Start the pipe, and wait for `bootstrap: piping` on its standard
  error, before the relay. Nothing waits for the other side: a stream that is
  opened while nothing listens on the socket is cut.
- **The workload's ports.** A program that listens on 127.0.0.1 on one of the
  relay's ports, or on 53, collides with the relay.
- **Names.** Nothing in this module sets the workload's resolver: point it at
  `127.0.0.1`, and let the gateway's DNS answer with `127.0.0.1`.

## When something ends

- A pipe that ends, also by a kill, cuts its connections. The relay takes that
  for a failure and resets the workload's connection, which therefore does not
  look complete.
- A new pipe removes the socket that is left at the path, and nothing else: a
  file, a directory or a link there is refused. It removes **any** socket, also
  one that another process listens on, so run one pipe per socket. The relay
  needs no restart.
- A pipe that stops removes the socket only if it is still the one it made, so
  the socket of a newer pipe stays. One that takes the path between that look
  and the removal loses its socket, and nothing reports it: stop the old pipe
  first.
- Once one side of a connection has ended what it sends, the other has to keep
  sending: after 2 minutes without a byte, or `idle_timeout_ms` if that is
  shorter, the connection is closed. The pipe cannot tell a relay that closed a
  connection from one that only ended its half, so this is what frees the place
  when a gateway never answers. A half-closed connection that still moves data
  goes on. The relay does not end its half on its own.
- A Unix socket has no reset: a reset by the gateway reaches the relay as a
  clean end. Only what runs inside the pipe, the TLS, can tell a complete stream
  from a cut one.
- SIGTERM and SIGINT stop the pipe: it removes the socket, gives the open
  connections `shutdown_timeout_ms` to end, cuts the rest and exits with 0. Give
  the container's stop at least that long.

## Limits

- **SELinux is not tested.** Two containers that share a volume may get
  different labels, and then the connection to the socket can be denied.
- The tests run on the loopback of one namespace and do not bind the low ports.
  They start no containers.
- The socket's permissions are the only check of who connects. Who passes it
  reaches the configured address and nothing else; the gateway still asks for
  the token.
- A name in `address` is resolved at every dial, by the resolver of the pipe:
  whoever controls that resolver chooses where the bytes go. TLS still fails at
  a wrong gateway.
- While bytes are queued for a gateway that has stopped reading, the pipe does
  not see that the relay closed the connection: its place is held until the idle
  timeout.
- A connection holds two buffers of 32 KiB. Beyond `max_connections` a new
  connection is closed at once.
