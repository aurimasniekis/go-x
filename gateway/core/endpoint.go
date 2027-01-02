package gateway

import (
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
)

// Endpoint maps the path "/Name" on the gateway to one upstream, for clients
// that cannot use a proxy or trust a certificate authority of their own.
//
// A request for "/Name/rest?query" becomes a request for Upstream followed by
// "/rest?query". The client never chooses the upstream.
type Endpoint struct {
	// Name is the first path segment, of letters, digits, "-", "_", "." and
	// "~", not starting with ".". It is compared as it is sent.
	Name string
	// Upstream is "https://api.example.com" or "http://host:port", with an
	// optional path that every request goes below, such as
	// "https://api.example.com/v1". No user, query or fragment.
	Upstream string
	// Plaintext accepts requests that reach the gateway without TLS. The
	// identity of the client and all it sends and receives then cross the
	// network unencrypted; only the gateway's own connection upstream is
	// protected as Upstream says. Default: such a request is refused with
	// "tls_required".
	Plaintext bool
	// Cookies lets the upstream's cookies reach the client, scoped to
	// "/Name", and lets the client's Cookie header go upstream when the
	// Verdict has KeepClientCredentials. Default: cookies are removed in both
	// directions.
	Cookies bool
}

// EndpointConfig configures [Gateway.NewEndpointHandler]. The zero value
// refuses every request.
type EndpointConfig struct {
	// Endpoints is the table of endpoints.
	Endpoints []Endpoint
	// Authenticator identifies the client of each request. It gets a copy of
	// the request that has the connection (TLS state, addresses, context), the
	// method, the host, the path and the IdentityHeaders, and no other header,
	// query or body, so that it cannot take identity from something that goes
	// upstream. Nil refuses every request.
	Authenticator Authenticator
	// IdentityHeaders name the headers that carry a client's identity, such as
	// "Authorization" for a client that sends a token as its API key. They are
	// removed, in every spelling, before a request goes upstream, whatever the
	// Verdict says. A request that carries none of them, and so every request
	// when there are none, is identified by its connection if at all, which a
	// browser on that client uses for any page it shows: one with a
	// Sec-Fetch-Site other than "same-origin" or "none", or with an Origin that
	// is not the scheme and Host the request was sent to, is then refused with
	// "cross_origin", whatever its method. One with neither header, as sent by
	// programs, is served. A header that a browser adds by itself, such as
	// Cookie, identifies no better than the connection and does not have this
	// protection. An Authenticator that falls back to the connection needs
	// Hosts too.
	IdentityHeaders []string
	// Hosts are the names under which clients reach the gateway, such as
	// "gateway" or "[fd00::1]", without a port. When set, a request whose Host
	// is none of them, on any port, is refused with "unknown_host", and a
	// Location that names one of them is removed. Set them always. They are
	// required for a Plaintext endpoint without IdentityHeaders, which a web
	// page could otherwise reach through a name of its own that resolves to
	// the gateway.
	Hosts []string
}

// route is a checked Endpoint.
type route struct {
	Endpoint
	scheme   string
	to       authority
	base     string // normalized path of Upstream without a trailing "/"
	identity []string
	hosts    []string

	retired bool // guarded by the gateway's mu
}

// EndpointHandler serves service endpoints. It is an [http.Handler], apart from
// the proxy: use it as the whole handler of an [http.Server] or behind a router
// that passes paths on unchanged. It is safe for concurrent use. The zero
// EndpointHandler refuses every request.
type EndpointHandler struct {
	g        *Gateway
	auth     Authenticator
	identity []string
	hosts    []string

	mu     sync.Mutex
	routes map[string]*route
}

// NewEndpointHandler returns the handler of the endpoints of c. Their requests
// have the identity, decisions, credentials, audit, limits and revocation of
// proxied ones: the [Decider] sees the upstream's scheme, host, port and path,
// with [Operation.Entry] [EntryEndpoint]. No CONNECT is decided, and the
// [TLSMode] has no part. It returns an error wrapping [ErrInvalidOption] for an
// endpoint, a header name or a host name it cannot serve, for a Plaintext
// endpoint with neither IdentityHeaders nor Hosts, and on a Gateway that was
// not made by [New].
func (g *Gateway) NewEndpointHandler(c EndpointConfig) (*EndpointHandler, error) {
	if g.pooled == nil {
		return nil, fmt.Errorf("%w: the zero Gateway", ErrInvalidOption)
	}
	h := &EndpointHandler{g: g, auth: c.Authenticator}
	for _, name := range c.Hosts {
		// A port would never match: the names are compared without one.
		bracketed := strings.HasPrefix(name, "[")
		a, err := parseAuthority(name, 1)
		if err != nil || bracketed && !strings.HasSuffix(name, "]") || !bracketed && strings.Contains(name, ":") {
			return nil, fmt.Errorf("%w: host %q", ErrInvalidOption, name)
		}
		h.hosts = append(h.hosts, a.host)
	}
	for _, name := range c.IdentityHeaders {
		if !validHeaderName(name) {
			return nil, fmt.Errorf("%w: identity header %q", ErrInvalidOption, name)
		}
		h.identity = append(h.identity, headerKey(name))
	}
	routes, err := h.compile(c.Endpoints)
	if err != nil {
		return nil, err
	}
	h.routes = routes
	return h, nil
}

// SetEndpoints replaces the table of endpoints. Open flows of an endpoint that
// was removed or changed in any field are cut at once, with the code "cut";
// the others go on. It returns an error wrapping [ErrInvalidOption] for a table
// that [Gateway.NewEndpointHandler] would refuse, and then changes nothing.
func (h *EndpointHandler) SetEndpoints(endpoints []Endpoint) error {
	if h.g == nil {
		return fmt.Errorf("%w: the zero EndpointHandler", ErrInvalidOption)
	}
	routes, err := h.compile(endpoints)
	if err != nil {
		return err
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	var gone []*route
	for name, old := range h.routes {
		if next, ok := routes[name]; ok && next.Endpoint == old.Endpoint {
			routes[name] = old
		} else {
			gone = append(gone, old)
		}
	}
	h.routes = routes
	h.g.retire(gone)
	return nil
}

func (h *EndpointHandler) compile(endpoints []Endpoint) (map[string]*route, error) {
	routes := make(map[string]*route, len(endpoints))
	for _, e := range endpoints {
		r, err := compileEndpoint(e)
		if err != nil {
			return nil, err
		}
		if _, twice := routes[e.Name]; twice {
			return nil, fmt.Errorf("%w: endpoint %q twice", ErrInvalidOption, e.Name)
		}
		if e.Plaintext && len(h.identity) == 0 && len(h.hosts) == 0 {
			return nil, fmt.Errorf("%w: endpoint %q: plaintext without IdentityHeaders needs Hosts", ErrInvalidOption, e.Name)
		}
		r.identity, r.hosts = h.identity, h.hosts
		routes[e.Name] = r
	}
	return routes, nil
}

func compileEndpoint(e Endpoint) (*route, error) {
	bad := func(what string) (*route, error) {
		return nil, fmt.Errorf("%w: endpoint %q: %s", ErrInvalidOption, e.Name, what)
	}
	if e.Name == "" || e.Name[0] == '.' {
		return bad("name")
	}
	for i := range len(e.Name) {
		if !unreserved(e.Name[i]) {
			return bad("name")
		}
	}
	scheme, rest, found := strings.Cut(e.Upstream, "://")
	var def uint16
	switch {
	case found && scheme == "https":
		def = 443
	case found && scheme == "http":
		def = 80
	default:
		return bad("the upstream is not an http or https URL")
	}
	host, path := rest, ""
	if i := strings.IndexByte(rest, '/'); i >= 0 {
		host, path = rest[:i], rest[i:]
	}
	to, err := parseAuthority(host, def)
	if err != nil {
		return bad("upstream host")
	}
	if path != "" {
		t, err := parseTarget(path)
		if err != nil || t.path != path || strings.ContainsAny(path, "?#") {
			return bad("upstream path")
		}
	}
	return &route{Endpoint: e, scheme: scheme, to: to, base: strings.TrimSuffix(path, "/")}, nil
}

// ServeHTTP serves one request of an endpoint. A cut response ends with a panic
// of [http.ErrAbortHandler], as in [Gateway.ServeHTTP].
func (h *EndpointHandler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	g := h.g
	if g == nil {
		http.Error(w, "no endpoints", http.StatusNotFound)
		return
	}
	info := &flowInfo{started: g.now(), request: r}
	info.op.Entry = EntryEndpoint
	g.learn(r)
	if !g.begin() {
		g.refuse(w, info, refuseShutdown())
		return
	}
	defer g.active.Done()
	a := g.beginAttempt()
	defer g.endAttempt(a)

	id, ref := h.authenticate(r)
	if ref != nil {
		g.refuse(w, info, ref)
		return
	}
	info.identity, info.op.Identity = id, id

	if !strings.HasPrefix(r.RequestURI, "/") || r.Method == http.MethodConnect {
		g.refuse(w, info, refuseRequest())
		return
	}
	end := strings.IndexAny(r.RequestURI[1:], "/?") + 1
	if end == 0 {
		end = len(r.RequestURI)
	}
	name, rest := r.RequestURI[1:end], r.RequestURI[end:]
	h.mu.Lock()
	rt := h.routes[name]
	h.mu.Unlock()
	if rt == nil {
		g.refuse(w, info, refuseEndpoint())
		return
	}
	info.op.Endpoint, info.route = rt.Name, rt
	if r.TLS == nil && !rt.Plaintext {
		g.refuse(w, info, refuseNoTLS())
		return
	}
	if ref := h.admit(r); ref != nil {
		g.refuse(w, info, ref)
		return
	}
	raw := rt.base + rest
	if !strings.HasPrefix(raw, "/") {
		raw = "/" + raw
	}
	g.forward(r.Context(), w, r, info, a, rt.scheme, rt.to, raw)
}

func (h *EndpointHandler) authenticate(r *http.Request) (Identity, *refusal) {
	g := h.g
	if h.auth == nil {
		return Identity{}, refuseEndpointClient()
	}
	id, err := h.auth.Authenticate(r.Context(), h.identityOnly(r))
	switch {
	case err != nil:
		g.log.Debug("gateway: authentication refused", slog.Any("error", err))
		return Identity{}, refuseEndpointClient()
	case id.ID == "", !id.ExpiresAt.IsZero() && !id.ExpiresAt.After(g.now()):
		return Identity{}, refuseEndpointClient()
	}
	return id, nil
}

// admit refuses a request that a web page may have made a browser send.
func (h *EndpointHandler) admit(r *http.Request) *refusal {
	def := uint16(80)
	if r.TLS != nil {
		def = 443
	}
	if len(h.hosts) > 0 {
		to, err := parseAuthority(r.Host, def)
		if err != nil || !slices.Contains(h.hosts, to.host) {
			return refuseUnknownHost()
		}
	}
	// A request without any identity header is identified by its connection,
	// if at all, which a browser uses for any page it shows.
	if !h.carriesIdentity(r) && !sameOrigin(r) {
		return refuseCrossOrigin()
	}
	return nil
}

// carriesIdentity reports a request with one of the IdentityHeaders.
func (h *EndpointHandler) carriesIdentity(r *http.Request) bool {
	for name := range r.Header {
		if slices.Contains(h.identity, headerKey(name)) {
			return true
		}
	}
	return false
}

// sameOrigin reports a request that no page of another origin made, as far as
// its headers tell.
func sameOrigin(r *http.Request) bool {
	for _, v := range r.Header.Values("Sec-Fetch-Site") {
		if v != "same-origin" && v != "none" {
			return false
		}
	}
	for _, v := range r.Header.Values("Origin") {
		scheme, host, _ := strings.Cut(v, "://")
		var def uint16
		switch {
		case scheme == "https":
			def = 443
		// Without TLS here, something in front may still have ended it.
		case scheme == "http" && r.TLS == nil:
			def = 80
		default:
			return false
		}
		from, err := parseAuthority(host, def)
		if err != nil {
			return false
		}
		to, err := parseAuthority(r.Host, def)
		if err != nil || from != to {
			return false
		}
	}
	return true
}

// identityOnly is what the Authenticator sees of a request.
func (h *EndpointHandler) identityOnly(r *http.Request) *http.Request {
	c := r.Clone(r.Context())
	header := http.Header{}
	for name, values := range c.Header {
		if slices.Contains(h.identity, headerKey(name)) {
			header[name] = values
		}
	}
	c.Header = header
	c.URL = &url.URL{Path: r.URL.Path, RawPath: r.URL.RawPath}
	c.RequestURI = r.URL.EscapedPath()
	c.Body, c.GetBody, c.ContentLength, c.Trailer, c.TransferEncoding = http.NoBody, nil, 0, nil, nil
	c.Form, c.PostForm, c.MultipartForm = nil, nil, nil
	return c
}

// bind records which endpoint a flow belongs to, and is false when that has
// already been replaced.
func (g *Gateway) bind(f *flow, rt *route) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	f.route = rt
	return !rt.retired
}

// retire cuts the flows of endpoints that are gone.
func (g *Gateway) retire(gone []*route) {
	if len(gone) == 0 {
		return
	}
	g.mu.Lock()
	for _, rt := range gone {
		rt.retired = true
	}
	var theirs []*flow
	for f := range g.flows {
		if f.route != nil && f.route.retired {
			theirs = append(theirs, f)
		}
	}
	g.mu.Unlock()
	cut(theirs, errCut)
}
