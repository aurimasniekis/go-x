---
title: Unix sockets and stdio bridges
weight: 50
summary: "Reach services on the target as a net.Conn: DialUnix for Unix sockets locally and over SSH, DialCommand for stdio servers and socket bridges in containers, and how Conn closes and reports errors."
---

Many services listen on a Unix socket (the Docker API, databases, agents)
or speak a protocol over standard input and output (language servers, MCP
servers, `socat` bridges). A Host turns both into a `net.Conn`, so any
client library that accepts a dialer or a connection works across targets.

| You have | Use | Works on |
| -------- | --- | -------- |
| a Unix socket path | `DialUnix(ctx, path)` | local, SSH |
| a program that talks over stdio | `DialCommand(ctx, name, arg...)` | every target |
| a Unix socket in a container | `DialCommand` with `socat` or `nc -U` | every target |

## DialUnix

```go
conn, err := h.DialUnix(ctx, "/run/app/app.sock")
if err != nil {
    return err
}
defer conn.Close()
```

`path` is an absolute path on the target (`fs.ErrInvalid` otherwise).

- **Locally** it dials the socket directly and returns the standard
  library's connection.
- **Over SSH** it first checks that `path` is a socket, returning a
  `*fs.PathError` wrapping `fs.ErrNotExist` if it is not, then runs
  `ssh -W path` over the Host's shared connection. The returned `*Conn`
  carries the socket's bytes over the SSH channel. The server must allow
  stream-local forwarding (`AllowStreamLocalForwarding`, on by default in
  OpenSSH), and the login user needs permission to connect to the socket,
  since the server opens it as that user.
- **In a container** it returns `errors.ErrUnsupported`. Use a bridge, as
  below.

`ctx` bounds the dial; the connection then lives until you close it.

### An HTTP API on a socket

Pass `DialUnix` as the dialer of an `http.Transport` to call an HTTP API
that listens on a socket, here the Docker Engine API of a remote server:

```go
server, err := hostexec.SSH("deploy@build.example.com")
if err != nil {
    return err
}
defer server.Close()

client := &http.Client{Transport: &http.Transport{
    DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
        return server.DialUnix(ctx, "/var/run/docker.sock")
    },
}}
req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://docker/v1.47/version", nil)
if err != nil {
    return err
}
resp, err := client.Do(req)
```

The host name in the URL is ignored by the dialer; any name works. Each
new HTTP connection is one more `ssh -W` channel on the shared SSH
connection.

## DialCommand

```go
conn, err := h.DialCommand(ctx, "socat", "-", "UNIX-CONNECT:/run/app/app.sock")
```

`DialCommand` starts a program on the target and returns a `*Conn`: reads
return the program's standard output, writes go to its standard input. It
fits two cases.

**Programs that are the server.** Language servers, MCP servers and other
JSON-RPC-over-stdio tools are started per connection. Hand the `Conn` to
the client library:

```go
conn, err := h.DialCommand(ctx, "language-server", "--stdio")
if err != nil {
    return err
}
defer conn.Close()
// e.g. jsonrpc2.NewConn(conn), or a bufio.Reader for line protocols
```

**Bridges to sockets the Host cannot dial.** In containers, or for TCP
ports that listen only on the target's loopback, a bridge program
connects to the service and relays:

```go
// A Unix socket in a container. The image needs socat.
conn, err := box.DialCommand(ctx, "socat", "-", "UNIX-CONNECT:/run/app.sock")

// A port bound to 127.0.0.1 on the server.
conn, err := server.DialCommand(ctx, "socat", "-", "TCP:127.0.0.1:5432")

// nc works too where it supports Unix sockets (OpenBSD netcat).
conn, err := box.DialCommand(ctx, "nc", "-U", "/run/app.sock")
```

The stream is binary-safe from the first byte the program writes:
anything the login shell prints before the program starts never reaches
the `Conn`. Like `Cmd`, the program gets the Host's `WithEnv`, `WithUnset`
and `WithDir`, and its arguments are visible to other users of the target.

`ctx` bounds the start only; the program runs until you close the `Conn` or
it exits. Errors are those of `Cmd.Start`: a missing program wraps
`ErrNotFound`, an unreachable target is a `*TransportError`.

## Conn

Both methods return a connection that implements `net.Conn` (`DialUnix` on
the local machine returns the standard library's; everything else is a
`*hostexec.Conn`). For a `*hostexec.Conn`:

- **Deadlines** work: `SetDeadline`, `SetReadDeadline` and
  `SetWriteDeadline`. A timed-out call returns an error for which
  `errors.Is(err, os.ErrDeadlineExceeded)` is true.
- **Half-close**: `CloseWrite` closes the program's standard input, so it
  reads EOF, while you keep reading its output. Use it for request then
  response protocols that end the request with EOF.
- **EOF**: `Read` returns `io.EOF` once the program has closed its output,
  usually because it exited.
- **Concurrency**: one goroutine may read while another writes; `Close`
  may be called at any time, also to unblock them.
- **Addresses**: `LocalAddr` is `local`; `RemoteAddr` names the target and
  the program, such as `ssh:deploy@build.example.com socat - UNIX-CONNECT:/run/app.sock`.
  Both report the network `hostexec`.

```go
conn, err := h.DialCommand(ctx, "socat", "-", "UNIX-CONNECT:/run/app.sock")
if err != nil {
    return err
}
defer conn.Close()

if err := conn.SetDeadline(time.Now().Add(30 * time.Second)); err != nil {
    return err
}
if _, err := conn.Write(request); err != nil {
    return err
}
if err := conn.(interface{ CloseWrite() error }).CloseWrite(); err != nil {
    return err
}
response, err := io.ReadAll(conn)
```

`DialCommand` returns a `*hostexec.Conn`, so the type assertion is not
needed there (`conn.CloseWrite()` works directly); it is shown for code
that holds a plain `net.Conn` from either method.

### Close and its error

`Close` closes both directions, then waits up to `DefaultWaitDelay` (10s)
for the program to exit before it kills it. It returns the program's own
failure, if it had one:

- an `*ExitError` whose `Stderr` holds the end of the program's standard
  error, when it exited non-zero (a bridge that could not reach the
  socket, for example: `socat` prints why);
- a `*TransportError` when the SSH connection failed;
- nil when the program exited cleanly, when `Close` had to kill it, or
  when it died of SIGPIPE because `Close` closed its output first (the
  local machine only: remote targets report the signal as an exit code).
  For `DialUnix` over SSH, ssh's exit status counts only when ssh printed
  an error.

Later calls return the same result. Check the error of `Close` when you
need to know why a connection ended early; ignoring it is fine for
cleanup.

The [DialCommand and DialUnix examples](examples.md) run locally. For the
SSH and container requirements, see [Choosing a target](targets.md).
