package gateway

import (
	"bytes"
	"context"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// webSocket reports a request that asks to change to the WebSocket protocol
// and nothing else, in the only form the gateway carries.
func webSocket(r *http.Request) bool {
	if r.Method != http.MethodGet || r.ProtoMajor != 1 || r.ProtoMinor < 1 {
		return false
	}
	var asked []string
	for _, p := range tokens(r.Header, "Upgrade") {
		if !strings.EqualFold(p, "h2c") {
			asked = append(asked, p)
		}
	}
	if len(asked) != 1 || !strings.EqualFold(asked[0], "websocket") {
		return false
	}
	for _, p := range tokens(r.Header, "Connection") {
		if strings.EqualFold(p, "upgrade") {
			return true
		}
	}
	return false
}

// tokens returns the comma separated values of a header.
func tokens(h http.Header, name string) []string {
	var all []string
	for _, v := range h.Values(name) {
		for p := range strings.SplitSeq(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				all = append(all, p)
			}
		}
	}
	return all
}

// upgrade takes over the client's connection after the upstream has switched
// protocols, and copies between the two. resp is the 101 response, and rewrite
// makes its headers those the client gets.
func (g *Gateway) upgrade(w http.ResponseWriter, resp *http.Response, info *flowInfo, f *flow, conn *clientConn, rewrite func(http.Header)) {
	fail := func(err error) {
		g.log.Warn("gateway: upgrade", slog.String("flow", f.id), slog.Any("error", err))
		ref := refuseUpstream()
		// Taking over the connection fails too when the flow has been cut.
		if f.ctx.Err() != nil {
			ref = refusalFor(context.Cause(f.ctx))
		}
		g.writeRefusal(w, ref)
		g.recordEnd(f.ctx, info, Summary{Status: ref.status, Code: ref.code})
	}
	upstream, ok := resp.Body.(io.ReadWriteCloser)
	switched := tokens(resp.Header, "Upgrade")
	if !ok || len(switched) != 1 || !strings.EqualFold(switched[0], "websocket") {
		_ = resp.Body.Close()
		fail(errStatus)
		return
	}
	defer func() { _ = upstream.Close() }()

	rewrite(resp.Header)
	resp.Header.Set("Connection", "Upgrade")
	resp.Header.Set("Upgrade", "websocket")
	var head bytes.Buffer
	head.WriteString("HTTP/1.1 101 Switching Protocols\r\n")
	_ = resp.Header.Write(&head) // a Buffer does not fail
	head.WriteString("\r\n")

	// From here the connection is cut by closing it.
	conn.stop()
	client, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		fail(err)
		return
	}
	if rw.Reader.Buffered() > 0 {
		// What the server has read behind the request belongs upstream.
		client = &bufferedConn{Conn: client, r: rw.Reader}
	}
	defer func() { _ = client.Close() }()
	if err := client.SetDeadline(time.Time{}); err != nil {
		g.recordEnd(f.ctx, info, Summary{Code: lostClient(f)})
		return
	}
	sent, received, code := g.splice(f, client, upstream, head.Bytes())
	g.recordEnd(f.ctx, info, Summary{Status: http.StatusSwitchingProtocols, Code: code, Sent: sent, Received: received})
}

// splice writes head to the client and then copies bytes both ways until both
// sides are done or the flow is cut. It closes neither unless the flow is cut,
// a side fails or nothing was carried for the idle timeout. The code is not
// empty when the flow was cut.
func (g *Gateway) splice(f *flow, client net.Conn, upstream io.ReadWriteCloser, head []byte) (sent, received int64, code string) {
	var closed sync.WaitGroup
	closed.Add(1)
	release := context.AfterFunc(f.ctx, func() {
		defer closed.Done()
		// Neither side must take a cut connection for a finished one. The
		// upstream goes first: nothing read from the client after that can
		// end what it has received.
		if cutByGateway(context.Cause(f.ctx)) {
			abortUpstream(upstream)
			abort(client)
		} else {
			_ = client.Close()
			_ = upstream.Close()
		}
	})

	var out, in, last atomic.Int64
	last.Store(g.clock.Now().UnixNano())
	var copies sync.WaitGroup
	broken := func() {
		abortUpstream(upstream)
		abort(client)
	}
	pipe := func(dst, src io.ReadWriteCloser, n *atomic.Int64) {
		buf := make([]byte, 32<<10)
		for {
			read, err := src.Read(buf)
			if read > 0 {
				last.Store(g.clock.Now().UnixNano())
				wrote, werr := dst.Write(buf[:read])
				n.Add(int64(wrote))
				if werr != nil {
					err = werr
				}
			}
			if err != nil {
				// The end of a side that the gateway has cut is not that of
				// the connection: passing it on would tell the other side
				// that it has everything.
				if errors.Is(err, io.EOF) && !cutByGateway(context.Cause(f.ctx)) {
					_ = closeWrite(dst) // half close: the other way goes on
				} else {
					broken()
				}
				return
			}
		}
	}
	if len(head) > 0 {
		if _, err := client.Write(head); err != nil {
			broken()
		}
	}
	copies.Go(func() { pipe(upstream, client, &out) })
	copies.Go(func() { pipe(client, upstream, &in) })
	finished := make(chan struct{})
	go func() {
		copies.Wait()
		close(finished)
	}()

	idle := g.clock.After(g.idleTimeout)
	for waiting := true; waiting; {
		select {
		case <-finished:
			waiting = false
		case <-idle:
			quiet := g.clock.Now().Sub(time.Unix(0, last.Load()))
			if quiet >= g.idleTimeout {
				f.cancel(errIdle)
				idle = nil
				continue
			}
			idle = g.clock.After(g.idleTimeout - quiet)
		}
	}
	if f.ctx.Err() != nil {
		code = causeCode(context.Cause(f.ctx))
	}
	if !release() {
		closed.Wait()
	}
	return out.Load(), in.Load(), code
}

// abortUpstream ends the upstream side of a connection as a failure. That of
// an upgraded connection is not a net.Conn, and can only be closed.
func abortUpstream(u io.ReadWriteCloser) {
	if c, ok := u.(net.Conn); ok {
		abort(c)
		return
	}
	_ = u.Close()
}

// cutByGateway reports a cause of a flow's end that is the gateway's doing.
func cutByGateway(cause error) bool {
	for _, ours := range []error{errDisconnected, errRevoked, errExpired, errShutdown, errIdle, errCut} {
		if errors.Is(cause, ours) {
			return true
		}
	}
	return false
}
