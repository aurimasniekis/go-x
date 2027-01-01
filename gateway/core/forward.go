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
		Host: to.host, Port: to.port, Inspected: true,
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

	if g.classifier != nil {
		if name, resource, ok := g.classifier.Classify(info.op); ok {
			info.op.Name, info.op.Resource = name, maps.Clone(resource)
		}
	}

	// Cutting the flow also unblocks reads from and writes to a slow client.
	conn := &clientConn{rc: http.NewResponseController(w)}
	conn.stop = sync.OnceFunc(conn.cutWith(f.ctx)) //nolint:contextcheck // f.ctx is the request's context, made cancelable
	defer conn.stop()

	body := &requestBody{source: r.Body, length: r.ContentLength, rc: conn.rc, returned: make(chan struct{})}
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
		g.refuse(w, info, ref)
		return
	}
	f.run(d)
	g.send(w, r, info, f, d, conn, body, to, def, t)
}

// send runs an allowed request.
func (g *Gateway) send(w http.ResponseWriter, r *http.Request, info *flowInfo, f *flow, d decision, conn *clientConn, body *requestBody, to authority, def uint16, t target) {
	v := d.verdict
	limit := v.MaxBody
	switch {
	case limit == 0:
		limit = g.maxBody
	case limit < 0:
		limit = 0
	}
	websocket := info.op.Protocol == ProtocolWebSocket
	if websocket && !v.Upgrade {
		g.refuse(w, info, refuseUpgradeDenied())
		return
	}
	// A body limit cannot be carried out on the messages that follow an
	// upgrade.
	if websocket && v.MaxBody != 0 {
		g.refuse(w, info, refuseUpgradeRules())
		return
	}
	if r.ContentLength > limit || int64(len(body.buffered)) > limit {
		g.refuse(w, info, refuseBodySize())
		return
	}
	if v.Credential != "" && g.credentials == nil {
		g.refuse(w, info, refuseCredential())
		return
	}

	out := (&http.Request{
		Method: info.op.Method,
		URL: &url.URL{
			Scheme: info.op.Scheme, Host: to.string(def),
			Path: t.decoded, RawPath: t.path, RawQuery: t.query,
		},
		Host:   to.string(def),
		Header: g.requestHeader(r.Header, v),
	}).WithContext(f.ctx)
	if websocket {
		// The gateway's own words: the client's were removed with the
		// other headers of one connection.
		out.Header.Set("Connection", "Upgrade")
		out.Header.Set("Upgrade", "websocket")
	}
	sent := body.attach(out, limit)
	judged := judgedOf(out)

	if !g.recordStart(f.ctx, info) {
		g.refuse(w, info, refuseAudit())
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
			g.writeRefusal(w, refuseCredential())
			g.recordEnd(f.ctx, info, Summary{Status: refuseCredential().status, Code: refuseCredential().code})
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
	if err != nil {
		var ref *refusal
		switch {
		case f.ctx.Err() != nil:
			ref = refusalFor(context.Cause(f.ctx))
		case body.exceeded.Load():
			ref = refuseBodySize()
		case errors.Is(err, netpolicy.ErrBlockedAddress):
			ref = refuseAddress()
		default:
			g.log.Warn("gateway: upstream", slog.String("flow", f.id), slog.Any("error", err))
			ref = refuseUpstream()
		}
		if unread() {
			w.Header().Set("Connection", "close")
		}
		g.writeRefusal(w, ref)
		g.recordEnd(f.ctx, info, Summary{Status: ref.status, Code: ref.code, Sent: sent.Load()})
		if unread() {
			conn.drain(body.source, g.bodyWait())
		}
		return
	}
	status = resp.StatusCode
	if switched {
		g.upgrade(w, resp, info, f, conn)
		return
	}
	closing := unread()
	if closing {
		w.Header().Set("Connection", "close")
	}
	received, code := g.respond(w, resp, f, conn)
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

// respond copies the response to the client. The code is not empty when the
// copy was cut.
func (g *Gateway) respond(w http.ResponseWriter, resp *http.Response, f *flow, conn *clientConn) (int64, string) {
	h := w.Header()
	removeHopHeaders(resp.Header)
	resp.Header.Del("Alt-Svc") // it would send the client around the gateway
	maps.Copy(h, resp.Header)
	for k := range resp.Trailer {
		h.Add("Trailer", k)
	}
	conn.streaming()
	w.WriteHeader(resp.StatusCode)

	var n int64
	buf := make([]byte, 32<<10)
	// The headers go out at once: the body of a stream may be long in coming.
	writeErr := conn.rc.Flush()
	for writeErr == nil && f.ctx.Err() == nil {
		read, err := resp.Body.Read(buf)
		if read > 0 {
			var wrote int
			wrote, writeErr = w.Write(buf[:read])
			n += int64(wrote)
			if writeErr == nil {
				writeErr = conn.rc.Flush()
			}
		}
		switch {
		case writeErr != nil:
		case errors.Is(err, io.EOF):
			if f.ctx.Err() != nil {
				return n, causeCode(context.Cause(f.ctx))
			}
			for k, values := range resp.Trailer {
				h[http.TrailerPrefix+k] = values
			}
			return n, ""
		case err != nil:
			if f.ctx.Err() == nil {
				g.log.Warn("gateway: upstream body", slog.String("flow", f.id), slog.Any("error", err))
				return n, refuseUpstream().code
			}
		}
	}
	if f.ctx.Err() != nil {
		return n, causeCode(context.Cause(f.ctx))
	}
	return n, "client_gone"
}

// clientConn cuts the client side of one request or stream.
type clientConn struct {
	rc      *http.ResponseController
	stop    func() // ends the cutting; safe to call twice
	mu      sync.Mutex
	started bool // the response has started
	cut     bool
}

func (c *clientConn) cutWith(ctx context.Context) (stop func()) {
	done := make(chan struct{})
	release := context.AfterFunc(ctx, func() {
		defer close(done)
		c.mu.Lock()
		defer c.mu.Unlock()
		c.cut = true
		// A writer that has no deadlines, as in a test recorder, returns
		// an error here; the flow's context still stops the copy.
		_ = c.rc.SetReadDeadline(aLongTimeAgo())
		if c.started {
			_ = c.rc.SetWriteDeadline(aLongTimeAgo())
		}
	})
	return func() {
		if !release() {
			<-done
		}
	}
}

// streaming says that from now on a cut must also fail writes. A refusal
// written before that must still reach the client.
func (c *clientConn) streaming() {
	c.mu.Lock()
	defer c.mu.Unlock()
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
	rc     *http.ResponseController

	// returned is closed when Decide has returned, which interrupts a read
	// for it that is still going on.
	returned chan struct{}

	mu       sync.Mutex
	sealed   bool
	buffered []byte
	complete bool // buffered is the whole body
	broken   error

	exceeded atomic.Bool
	ended    atomic.Bool // the end of the client's body has been read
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
		_ = b.rc.SetReadDeadline(aLongTimeAgo())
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
		ended:    &b.ended,
	}
	return sent
}

type limitedBody struct {
	r        io.Reader
	left     int64
	sent     *atomic.Int64
	exceeded *atomic.Bool
	ended    *atomic.Bool
}

func (l *limitedBody) Read(p []byte) (int, error) {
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
	if errors.Is(err, io.EOF) {
		l.ended.Store(true)
	}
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
	case "x-http-method-override", "x-http-method", "x-method-override",
		"x-original-url", "x-rewrite-url", "x-forwarded-host", "x-forwarded-server",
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

func (g *Gateway) requestHeader(in http.Header, v Verdict) http.Header {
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
	}
	if trailers {
		h.Set("Te", "trailers") // gRPC needs it
	}
	if h.Get("User-Agent") == "" {
		h.Set("User-Agent", "") // or net/http adds its own
	}
	return h
}
