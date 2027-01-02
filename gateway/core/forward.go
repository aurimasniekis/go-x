package gateway

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/aurimasniekis/go-x/netpolicy"
)

// judged is what Credentials may not change.
type judged struct {
	method, scheme, urlHost, host, path string
	body                                io.ReadCloser
	length                              int64
}

func judgedOf(r *http.Request) judged {
	return judged{r.Method, r.URL.Scheme, r.URL.Host, r.Host, r.URL.EscapedPath(), r.Body, r.ContentLength}
}

// check refuses a request that is no longer the one that was decided. The query
// may differ: a scheme may sign or authenticate in it.
func (j judged) check(r *http.Request) error {
	if r.URL == nil || r.URL.Opaque != "" || r.URL.User != nil || judgedOf(r) != j {
		return errAltered
	}
	return nil
}

// serveProxy handles a plain HTTP request with an absolute URL.
func (g *Gateway) serveProxy(w http.ResponseWriter, r *http.Request, info *flowInfo, a *attempt) {
	scheme, rest, found := strings.Cut(r.RequestURI, "://")
	if !found || !strings.EqualFold(scheme, "http") {
		g.refuse(w, info, refuseRequest())
		return
	}
	end := strings.IndexAny(rest, "/?")
	if end < 0 {
		end = len(rest)
	}
	host, raw := rest[:end], rest[end:]
	if !strings.HasPrefix(raw, "/") {
		raw = "/" + raw
	}
	to, err := parseAuthority(host, 80)
	if err != nil {
		g.refuse(w, info, refuseHost())
		return
	}
	g.forward(r.Context(), w, r, info, a, "http", to, raw)
}

// forward decides one request and sends it upstream. parent is the context the
// flow ends with.
func (g *Gateway) forward(parent context.Context, w http.ResponseWriter, r *http.Request, info *flowInfo, a *attempt, scheme string, to authority, raw string) {
	def := uint16(80)
	if scheme == "https" {
		def = 443
	}
	entry := info.op.Entry
	if entry == "" {
		entry = EntryProxy
	}
	info.op = Operation{
		Identity: info.identity, Protocol: ProtocolHTTP, Entry: entry, Scheme: scheme,
		Host: to.host, Port: to.port, Inspected: true, Endpoint: info.op.Endpoint,
	}
	if upgrades(r) {
		if !webSocket(r) {
			g.refuse(w, info, refuseUpgrade())
			return
		}
		info.op.Protocol = ProtocolWebSocket
		if r.ContentLength != 0 {
			g.refuse(w, info, refuseRequest())
			return
		}
	}
	switch {
	case to.ip && !g.ipLiterals:
		g.refuse(w, info, refuseIPLiteral())
		return
	case !validMethod(r.Method), r.Method == http.MethodConnect, r.Method == http.MethodTrace, r.Method == "TRACK":
		// TRACE echoes the request, credential included.
		g.refuse(w, info, refuseMethod())
		return
	}
	t, err := parseTarget(raw)
	if err != nil {
		g.refuse(w, info, refusePath())
		return
	}
	info.op.Method, info.op.Path, info.op.Query = r.Method, t.path, t.query

	f, ref := g.open(parent, info.identity, a)
	if ref != nil {
		g.refuse(w, info, ref)
		return
	}
	defer g.close(f)
	info.op.FlowID = f.id
	if info.route != nil && !g.bind(f, info.route) {
		g.refuse(w, info, refusalFor(errCut))
		return
	}

	if g.classifier != nil {
		if name, resource, ok := g.classifier.Classify(info.op); ok {
			info.op.Name, info.op.Resource = name, maps.Clone(resource)
		}
	}

	// Cutting the flow also unblocks reads from and writes to a slow client.
	body := &requestBody{source: r.Body, length: r.ContentLength, returned: make(chan struct{})}
	body.ended.Store(r.ContentLength == 0)
	if r.Body != nil {
		body.source = endNoted{r.Body, &body.ended}
	}
	conn := &clientConn{
		rc: http.NewResponseController(w), bodyRead: body.ended.Load,
		http1: r.ProtoMajor == 1, head: r.Method == http.MethodHead,
	}
	body.failReads = conn.failReads
	conn.stop = sync.OnceFunc(conn.cutWith(f.ctx)) //nolint:contextcheck // f.ctx is the request's context, made cancelable
	defer conn.stop()

	op := info.op
	op.BodyDigest = func(ctx context.Context, limit int64) ([32]byte, error) {
		// One below the maximum, so that the byte that tells a longer body
		// apart can still be asked for.
		return body.digest(ctx, min(limit, g.maxBuffered, math.MaxInt64-1))
	}
	d, ref := g.authorize(f, op)
	body.seal()
	info.verdict = d.verdict
	broken := body.isBroken()
	if ref == nil && broken {
		ref = refuseRequest()
	}
	if ref != nil {
		// The read of a broken body has been given up: no more time for it.
		ref.keepDeadline = ref.keepDeadline || broken
		conn.refusing(f.ctx.Err() != nil, w, ref)
		g.refuse(w, info, ref)
		return
	}
	f.run(d)
	g.send(w, r, info, f, d, conn, body, to, def, t)
}

// send runs an allowed request.
func (g *Gateway) send(w http.ResponseWriter, r *http.Request, info *flowInfo, f *flow, d decision, conn *clientConn, body *requestBody, to authority, def uint16, t target) {
	v := d.verdict
	// The flow can be cut by now, so every refusal from here on settles what a
	// cut has done to the connection first.
	refuse := func(ref *refusal) {
		conn.refusing(f.ctx.Err() != nil, w, ref)
		g.refuse(w, info, ref)
	}
	limit := v.MaxBody
	switch {
	case limit == 0:
		limit = g.maxBody
	case limit < 0:
		limit = 0
	}
	websocket := info.op.Protocol == ProtocolWebSocket
	if websocket && !v.Upgrade {
		refuse(refuseUpgradeDenied())
		return
	}
	// A body limit cannot be carried out on the messages that follow an
	// upgrade.
	if websocket && (v.MaxBody != 0 || v.MaxResponse != 0) {
		refuse(refuseUpgradeRules())
		return
	}
	if r.ContentLength > limit || int64(len(body.buffered)) > limit {
		refuse(refuseBodySize())
		return
	}
	if v.Credential != "" && g.credentials == nil {
		refuse(refuseCredential())
		return
	}
	if !v.RequestHeaders.allowed(g.credentialHeaders) || !v.ResponseHeaders.allowed(g.credentialHeaders) ||
		info.route != nil && touchesRewritten(v.ResponseHeaders) {
		refuse(refuseTransform())
		return
	}

	out := (&http.Request{
		Method: info.op.Method,
		URL: &url.URL{
			Scheme: info.op.Scheme, Host: to.string(def),
			Path: t.decoded, RawPath: t.path, RawQuery: t.query,
		},
		Host:   to.string(def),
		Header: g.requestHeader(r.Header, v, info.route),
	}).WithContext(f.ctx)
	if websocket {
		// The gateway's own words: the client's were removed with the
		// other headers of one connection.
		out.Header.Set("Connection", "Upgrade")
		out.Header.Set("Upgrade", "websocket")
	}
	sent := body.attach(out, limit)
	judged := judgedOf(out)
	// What was decided, before Credentials can add to the query.
	decided := *out.URL

	if !g.recordStart(f.ctx, info) {
		refuse(refuseAudit())
		return
	}
	// A recorded start has an end, also when Credentials panics or exits.
	defer func() {
		if !info.ended {
			g.recordEnd(f.ctx, info, Summary{Code: refuseInternal().code, Sent: sent.Load()})
		}
	}()
	var done func(int)
	status := 0
	if v.Credential != "" {
		var err error
		done, err = g.credentials.Attach(f.ctx, info.identity.Tenant, v.Credential, out)
		if err == nil {
			err = judged.check(out)
		}
		if err != nil {
			g.log.Warn("gateway: attach credential", slog.String("flow", f.id), slog.Any("error", err))
			ref := refuseCredential()
			// Attach gives up when the flow is cut.
			if f.ctx.Err() != nil {
				ref = refusalFor(context.Cause(f.ctx))
			}
			conn.refusing(f.ctx.Err() != nil, w, ref)
			g.writeRefusal(w, ref)
			g.recordEnd(f.ctx, info, Summary{Status: ref.status, Code: ref.code})
			if done != nil {
				done(0)
			}
			return
		}
		// net/http would send what GetBody returns when it tries again on
		// another connection, which is not what was decided.
		out.GetBody = nil
		// Whatever Attach did to the request, the flow can still cut it.
		out = out.WithContext(f.ctx)
	}
	defer func() {
		if done != nil {
			done(status)
		}
	}()

	transport := g.pooled
	if v.KeepClientCredentials && v.Credential == "" {
		transport = g.single
	}
	// A response may start while the request body is still being sent.
	// HTTP/2 always can; this fails there and that is fine.
	_ = conn.rc.EnableFullDuplex()

	f.sent.Store(true)
	resp, err := transport.RoundTrip(out)
	// A client of HTTP/1 that is still sending when it is answered cannot use
	// its connection again. Full duplex leaves the server to think it can.
	unread := func() bool { return r.ProtoMajor == 1 && !body.finished(r.ContentLength, sent.Load()) }
	switched := err == nil && websocket && resp.StatusCode == http.StatusSwitchingProtocols
	if err == nil && !switched && (resp.StatusCode < 200 || resp.StatusCode > 999) {
		// A switch of protocols, or a status net/http panics on.
		_ = resp.Body.Close()
		err = fmt.Errorf("%w: %d", errStatus, resp.StatusCode)
	}
	if err == nil && !switched && v.MaxResponse != 0 && hasBody(out.Method, resp.StatusCode) {
		// A length that is too long, or none for a client that takes the end
		// of the connection for the end of the response.
		if resp.ContentLength > responseLimit(v) || resp.ContentLength < 0 && !r.ProtoAtLeast(1, 1) {
			status = resp.StatusCode
			_ = resp.Body.Close()
			err = errResponseSize
		}
	}
	if err != nil {
		var ref *refusal
		switch {
		case body.failed.Load():
			ref = refuseRequest()
		case f.ctx.Err() != nil:
			ref = refusalFor(context.Cause(f.ctx))
		case body.exceeded.Load():
			ref = refuseBodySize()
		case errors.Is(err, errResponseSize):
			ref = refuseResponseSize()
		case errors.Is(err, netpolicy.ErrBlockedAddress):
			ref = refuseAddress()
		default:
			g.log.Warn("gateway: upstream", slog.String("flow", f.id), slog.Any("error", err))
			ref = refuseUpstream()
		}
		if unread() {
			w.Header().Set("Connection", "close")
		} else if r.ProtoMajor == 1 {
			// The server reads the connection itself by now.
			ref.keepDeadline = true
		}
		conn.refusing(f.ctx.Err() != nil, w, ref)
		g.writeRefusal(w, ref)
		g.recordEnd(f.ctx, info, Summary{Status: ref.status, Code: ref.code, Sent: sent.Load()})
		// A body that cannot be read is not read here either.
		if unread() && !body.failed.Load() {
			conn.drain(body.source, g.bodyWait())
		}
		return
	}
	status = resp.StatusCode
	if switched {
		g.upgrade(w, resp, info, f, conn, func(h http.Header) { g.responseHeader(h, v, info, &decided) })
		return
	}
	closing := unread()
	if closing {
		w.Header().Set("Connection", "close")
	}
	limitTo := int64(-1) // no body to copy
	if hasBody(out.Method, resp.StatusCode) {
		limitTo = responseLimit(v)
	}
	g.responseHeader(resp.Header, v, info, &decided)
	received, code := g.respond(w, resp, f, conn, v.ResponseHeaders, info.route, limitTo)
	_ = resp.Body.Close()
	g.recordEnd(f.ctx, info, Summary{Status: status, Code: code, Sent: sent.Load(), Received: received})
	if code != "" {
		// End the response so that the client cannot take it as complete.
		panic(http.ErrAbortHandler)
	}
	if closing {
		conn.drain(body.source, g.bodyWait())
	}
}

// hasBody reports a response that carries a body.
func hasBody(method string, status int) bool {
	return method != http.MethodHead && status != http.StatusNoContent && status != http.StatusNotModified
}

// responseHeader makes the upstream's headers those the client gets.
func (g *Gateway) responseHeader(h http.Header, v Verdict, info *flowInfo, sent *url.URL) {
	removeHopHeaders(h)
	h.Del("Alt-Svc") // it would send the client around the gateway
	v.ResponseHeaders.apply(h)
	// After the transforms, so that what they set is rewritten too.
	if info.route != nil {
		info.route.response(h, sent, info.request.Host)
	}
}

// respond copies the response to the client, at most limit bytes of its body; a
// negative limit says that it has none. The code is not empty when the copy was cut.
//
// A response is whole when its last byte has been flushed to the client's
// connection without an error. Where the client can tell that from what it has
// (HTTP/1 with a stated length, or no body), nothing that happens later cuts
// it. Otherwise the server still has to mark the end once the handler returns,
// and a client that has left or a cut before that counts.
func (g *Gateway) respond(w http.ResponseWriter, resp *http.Response, f *flow, conn *clientConn, t HeaderTransform, rt *route, limit int64) (int64, string) {
	h := w.Header()
	maps.Copy(h, resp.Header)
	t.suppress(h)
	dropped := func(name string) bool { return t.removes(name) || rt != nil && dropsTrailer(name) }
	for k := range resp.Trailer {
		if !dropped(k) {
			h.Add("Trailer", k)
		}
	}
	conn.streaming(h)
	w.WriteHeader(resp.StatusCode)
	var n int64
	var whole bool
	// finish ends a copy that has passed on everything there was.
	finish := func() (int64, string) {
		if !conn.complete(f.ctx, whole) {
			return n, causeCode(context.Cause(f.ctx))
		}
		return n, ""
	}
	if limit < 0 {
		// A length that is stated here is not one of bytes to come: reading
		// the body would fail. The headers go out at once.
		if f.ctx.Err() != nil {
			return 0, causeCode(context.Cause(f.ctx))
		}
		err := conn.rc.Flush()
		// Over HTTP/2 the stream of a HEAD response can be closed, by the
		// server or by a client that is done with it, before Flush returns:
		// that error does not say that the headers were lost.
		if err != nil && conn.head && !conn.http1 && !cutByGateway(context.Cause(f.ctx)) {
			err = nil
		}
		if err != nil {
			return 0, lostClient(f)
		}
		// HTTP/2 ends the stream with the headers of a HEAD response, but
		// marks the end of other bodiless ones later.
		whole = conn.http1 || conn.head
		return finish()
	}

	// The length the client was told, if it can tell the end by it.
	stated := int64(-1)
	if conn.http1 {
		if v, err := strconv.ParseInt(h.Get("Content-Length"), 10, 64); err == nil {
			stated = v
		}
	}
	buf := make([]byte, 32<<10)
	// The headers go out at once: the body of a stream may be long in coming.
	writeErr := conn.rc.Flush()
	whole = writeErr == nil && stated == 0
	// Nothing is left to wait for in a response the client has in full: the
	// upstream may take its time to say so. Closing the body then gives the
	// rest of it up.
	for !whole && writeErr == nil && f.ctx.Err() == nil {
		read, err := resp.Body.Read(buf)
		over := int64(read) > limit-n
		if over {
			read = int(limit - n)
		}
		if read > 0 {
			var wrote int
			wrote, writeErr = w.Write(buf[:read])
			n += int64(wrote)
			if writeErr == nil {
				writeErr = conn.rc.Flush()
				whole = writeErr == nil && n == stated
			}
		}
		switch {
		case writeErr != nil:
		case over:
			if f.ctx.Err() != nil {
				return n, causeCode(context.Cause(f.ctx))
			}
			return n, refuseResponseSize().code
		case errors.Is(err, io.EOF):
			for k, values := range resp.Trailer {
				if !dropped(k) {
					h[http.TrailerPrefix+k] = values
				}
			}
			return finish()
		case whole:
			// What the upstream does after the last byte cuts nothing.
		case err != nil:
			if f.ctx.Err() == nil {
				g.log.Warn("gateway: upstream body", slog.String("flow", f.id), slog.Any("error", err))
				return n, refuseUpstream().code
			}
		}
	}
	switch {
	case whole:
		return finish()
	case f.ctx.Err() != nil:
		return n, causeCode(context.Cause(f.ctx))
	}
	return n, "client_gone"
}

// clientConn cuts the client side of one request or stream.
type clientConn struct {
	rc   *http.ResponseController
	stop func() // ends the cutting; safe to call twice
	// bodyRead reports that nothing is left to read of the request.
	bodyRead func() bool
	// http1 and head say how the client can tell where the response ends.
	http1, head bool

	mu      sync.Mutex
	started bool // the response has started
	cut     bool
	done    bool // the response is complete: a cut has nothing left to stop
	// readsFailed says that the reads of the connection have been failed. If
	// that met the server's own read, which starts when the request body ends
	// and before that can be noted, the connection's context has ended and
	// every request that followed would find its client gone: over HTTP/1
	// the connection ends with the response.
	readsFailed bool
}

// failReads ends reading from the client at once.
func (c *clientConn) failReads() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.failReadsLocked()
}

func (c *clientConn) failReadsLocked() {
	c.readsFailed = true
	// A writer that has no deadlines, as in a test recorder, returns an error
	// here; the flow's context still stops the copy.
	_ = c.rc.SetReadDeadline(aLongTimeAgo())
}

// closeIfSpoiled announces the end of a connection whose reads were failed.
func (c *clientConn) closeIfSpoiled(h http.Header) {
	if c.http1 && c.readsFailed {
		h.Set("Connection", "close")
	}
}

// refusing says that a refusal is about to be written: no later cut may touch
// the connection. A cut of a flow that has ended, which has not run yet, is
// carried out first.
func (c *clientConn) refusing(ended bool, w http.ResponseWriter, ref *refusal) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if ended {
		c.cutLocked()
	}
	c.done = true
	c.closeIfSpoiled(w.Header())
	// A request that has been read leaves the server reading the connection:
	// a deadline would fail that read if recording the refusal took long.
	if c.bodyRead() {
		ref.keepDeadline = true
	}
}

// complete says that all of the response has been passed on, before it is
// recorded, which can take long: a cut from now on must not harm the
// connection, which serves further requests. A cut that came just before is
// undone for it. It is false, and changes nothing, when the response is not
// whole and the flow has ended: the end of it is then still to be held back.
func (c *clientConn) complete(ctx context.Context, whole bool) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	// The cut takes the same lock, so none can fall between this and done.
	if !whole && ctx.Err() != nil {
		return false
	}
	c.done = true
	// net/http also clears the write deadline between requests; this does not
	// rely on that, for the flush the server still makes for this one.
	if c.cut && c.started {
		_ = c.rc.SetWriteDeadline(time.Time{})
	}
	return true
}

func (c *clientConn) cutWith(ctx context.Context) (stop func()) {
	done := make(chan struct{})
	release := context.AfterFunc(ctx, func() {
		defer close(done)
		c.mu.Lock()
		defer c.mu.Unlock()
		c.cutLocked()
	})
	return func() {
		if !release() {
			<-done
		}
	}
}

// cutLocked fails what is still open of the connection, unless the response is
// complete.
func (c *clientConn) cutLocked() {
	if c.done {
		return
	}
	c.cut = true
	// A request that has been read needs no read deadline, and must not get
	// one: the server's own read would fail.
	if c.bodyRead == nil || !c.bodyRead() {
		c.failReadsLocked()
	}
	if c.started {
		_ = c.rc.SetWriteDeadline(aLongTimeAgo())
	}
}

// streaming says that from now on a cut must also fail writes. A refusal
// written before that must still reach the client. h is the header of the
// response that starts; a cut after this cannot spoil a connection that h does
// not already end, since it fails no reads of a request that has been read.
func (c *clientConn) streaming(h http.Header) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.closeIfSpoiled(h)
	c.started = true
	if c.cut {
		_ = c.rc.SetWriteDeadline(aLongTimeAgo())
	}
}

// drain reads what is left of the body of an answered request, for a limited
// time, so that nothing is reading when the handler returns. net/http stops such
// a read with a deadline of its own, clears it, and would then wait for the rest
// without any.
func (c *clientConn) drain(source io.Reader, wait time.Duration) {
	if c.boundRead(wait) {
		_, _ = io.Copy(io.Discard, source)
	}
}

// boundRead limits how much longer the client can be read from. A connection
// that has been cut keeps its deadline, which has passed. It reports whether
// there is a limit: a writer without deadlines has none.
func (c *clientConn) boundRead(wait time.Duration) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	// Network timeouts use the wall clock.
	return c.cut || c.rc.SetReadDeadline(time.Now().Add(wait)) == nil
}

// aLongTimeAgo is a deadline that has passed.
func aLongTimeAgo() time.Time { return time.Unix(1, 0) }

// requestBody holds what the Decider read of a body and streams the rest.
type requestBody struct {
	source io.ReadCloser
	length int64
	// failReads ends reading from the client at once.
	failReads func()

	// returned is closed when Decide has returned, which interrupts a read
	// for it that is still going on.
	returned chan struct{}

	mu       sync.Mutex
	sealed   bool
	buffered []byte
	complete bool // buffered is the whole body
	broken   error

	exceeded atomic.Bool
	failed   atomic.Bool // reading it panicked or exited
	ended    atomic.Bool // the end of the client's body has been read
}

// endNoted notes the end of the client's body as soon as the server has reached
// it, also in a read for BodyDigest that stops at its limit. From then on the
// server reads the connection itself, and a cut must not disturb that: the
// requests that follow would find their client gone.
type endNoted struct {
	io.ReadCloser
	ended *atomic.Bool
}

func (b endNoted) Read(p []byte) (int, error) {
	n, err := b.ReadCloser.Read(p)
	if errors.Is(err, io.EOF) {
		b.ended.Store(true)
	}
	return n, err //nolint:wrapcheck // a Reader returns io.EOF as it is
}

// finished reports that nothing is left to read of a body of the length, of
// which sent bytes have been passed on.
func (b *requestBody) finished(length, sent int64) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.complete || b.ended.Load() || length >= 0 && sent >= length
}

func (b *requestBody) digest(ctx context.Context, limit int64) ([32]byte, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	var none [32]byte
	switch {
	case b.sealed:
		return none, errDigestTooLate
	case b.broken != nil:
		return none, b.broken
	case b.length > limit || int64(len(b.buffered)) > limit:
		return none, ErrBodyTooLarge
	}
	if !b.complete && b.source != nil {
		stop := b.interrupt(ctx)
		// One byte more than the limit tells a longer body apart.
		more, err := io.ReadAll(io.LimitReader(b.source, limit+1-int64(len(b.buffered))))
		stop()
		b.buffered = append(b.buffered, more...)
		if err != nil {
			b.broken = fmt.Errorf("%w: %w", errReadBody, err)
			return none, b.broken
		}
		if int64(len(b.buffered)) > limit {
			return none, ErrBodyTooLarge
		}
	}
	b.complete = true
	b.ended.Store(true)
	return sha256.Sum256(b.buffered), nil
}

// interrupt fails a blocked read of the body when ctx ends or Decide returns.
func (b *requestBody) interrupt(ctx context.Context) (stop func()) {
	finished, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		select {
		case <-ctx.Done():
		case <-b.returned:
		case <-finished:
			return
		}
		// A body that has ended blocks no read, and the server's own read
		// must not be failed.
		if !b.ended.Load() {
			b.failReads()
		}
	}()
	return func() {
		close(finished)
		<-done
	}
}

// isBroken reports a body that could not be read for BodyDigest.
func (b *requestBody) isBroken() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.broken != nil
}

// seal ends the use of BodyDigest.
func (b *requestBody) seal() {
	close(b.returned)
	b.mu.Lock()
	defer b.mu.Unlock()
	b.sealed = true
}

// attach sets the body of out to exactly what was read followed by the rest,
// within limit, and returns the count of bytes sent.
func (b *requestBody) attach(out *http.Request, limit int64) *atomic.Int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	sent := &atomic.Int64{}
	rest := b.source
	if b.complete || rest == nil {
		rest = http.NoBody
	}
	length := b.length
	if b.complete {
		length = int64(len(b.buffered))
	}
	if length == 0 {
		out.Body, out.ContentLength = http.NoBody, 0
		return sent
	}
	out.ContentLength = length
	out.Body = &limitedBody{
		r:        io.MultiReader(bytes.NewReader(b.buffered), rest),
		left:     limit,
		sent:     sent,
		exceeded: &b.exceeded,
		failed:   &b.failed,
	}
	return sent
}

type limitedBody struct {
	r        io.Reader
	left     int64
	sent     *atomic.Int64
	exceeded *atomic.Bool
	failed   *atomic.Bool
}

// Read is called by net/http on a goroutine of its own, and what it reads can
// be a reader that the application put around the body. A panic there would
// end the process, and a runtime.Goexit would skip net/http's own cleanup and
// leave the upstream waiting, so the read is done apart and either one becomes
// an error.
func (l *limitedBody) Read(p []byte) (int, error) {
	type result struct {
		n   int
		err error
	}
	done := make(chan result, 1)
	go func() {
		out := result{err: errBodyFailed}
		returned := false
		defer func() {
			if v := recover(); v != nil {
				out.err = fmt.Errorf("%w (%T)", errBodyFailed, v)
			}
			if !returned {
				l.failed.Store(true)
			}
			done <- out
		}()
		n, err := l.read(p)
		out, returned = result{n, err}, true
	}()
	out := <-done
	return out.n, out.err
}

func (l *limitedBody) read(p []byte) (int, error) {
	if int64(len(p))-1 > l.left { // not len(p) > left+1, which overflows
		p = p[:l.left+1]
	}
	n, err := l.r.Read(p)
	if int64(n) > l.left {
		l.exceeded.Store(true)
		return 0, ErrBodyTooLarge
	}
	l.left -= int64(n)
	l.sent.Add(int64(n))
	return n, err //nolint:wrapcheck // a Reader returns io.EOF as it is
}

// Close does not close the client's body: the server does.
func (l *limitedBody) Close() error { return nil }

// upgrades reports a request to change the protocol. "h2c" is an offer a
// server may ignore, which is what the gateway does.
func upgrades(r *http.Request) bool {
	for _, v := range r.Header.Values("Upgrade") {
		for p := range strings.SplitSeq(v, ",") {
			if p = strings.TrimSpace(p); p != "" && !strings.EqualFold(p, "h2c") {
				return true
			}
		}
	}
	return false
}

// isHopHeader reports a header that belongs to one connection.
func isHopHeader(key string) bool {
	switch key {
	case "connection", "keep-alive", "proxy-connection", "proxy-authenticate",
		"proxy-authorization", "te", "trailer", "transfer-encoding", "upgrade",
		"http2-settings":
		return true
	}
	return false
}

// isRewriteHeader reports a header that makes some servers run another method,
// path or host than the one that was decided.
func isRewriteHeader(key string) bool {
	switch key {
	case "x-http-method-override", "x-http-method", "x-method-override", "x-http-path-override",
		"x-original-url", "x-original-uri", "x-original-method", "x-original-host",
		"x-rewrite-url", "x-forwarded-host", "x-forwarded-server",
		"x-host", "x-forwarded-uri", "x-forwarded-prefix", "forwarded",
		// Framing is the gateway's to write.
		"host", "expect", "content-length":
		return true
	}
	return false
}

// isCredentialHeader reports a header that carries a client's own credential.
func isCredentialHeader(key string) bool {
	switch key {
	case "authorization", "cookie", "x-api-key", "api-key", "x-auth-token",
		"private-token", "x-goog-api-key":
		return true
	}
	return false
}

// headerKey folds the spellings that servers treat as one name.
func headerKey(name string) string {
	return strings.ReplaceAll(strings.ToLower(name), "_", "-")
}

// removeHopHeaders removes the headers of one connection, those Connection
// names included, in every spelling.
func removeHopHeaders(h http.Header) {
	var named []string
	for _, v := range h.Values("Connection") {
		for name := range strings.SplitSeq(v, ",") {
			named = append(named, headerKey(strings.TrimSpace(name)))
		}
	}
	for name := range h {
		if key := headerKey(name); isHopHeader(key) || slices.Contains(named, key) {
			delete(h, name)
		}
	}
}

func (g *Gateway) requestHeader(in http.Header, v Verdict, rt *route) http.Header {
	h := in.Clone()
	if h == nil {
		h = http.Header{}
	}
	trailers := slices.ContainsFunc(h.Values("Te"), func(v string) bool {
		return strings.EqualFold(strings.TrimSpace(v), "trailers")
	})
	removeHopHeaders(h)
	keep := v.KeepClientCredentials && v.Credential == ""
	for name := range h {
		key := headerKey(name)
		if isRewriteHeader(key) || isHopHeader(key) ||
			!keep && (isCredentialHeader(key) || slices.Contains(g.credentialHeaders, key)) {
			delete(h, name)
		}
		// On an endpoint the client's cookies are those of the gateway's
		// origin, and its identity is for the gateway only.
		if rt != nil && (key == "cookie" && !rt.Cookies || slices.Contains(rt.identity, key)) {
			delete(h, name)
		}
	}
	v.RequestHeaders.apply(h)
	if trailers {
		h.Set("Te", "trailers") // gRPC needs it
	}
	if h.Get("User-Agent") == "" {
		h.Set("User-Agent", "") // or net/http adds its own
	}
	return h
}
