package gateway

import (
	"fmt"
	"net/url"
	"strings"
)

// Route names one kind of request. It matches only an inspected or plain HTTP
// request.
type Route struct {
	// Host is an exact host name, or "*.example.com" for exactly one more
	// label. Required.
	Host string `json:"host"`
	// Port is the upstream port; zero means the default of the request's
	// scheme, 443 for https and 80 for http.
	Port uint16 `json:"port,omitempty"`
	// Method is the method, or "" for any.
	Method string `json:"method,omitempty"`
	// Path is matched segment by segment against [Operation.Path]. A segment
	// "{key}" matches one non-empty segment and puts its decoded value into
	// [Operation.Resource]; a last segment "{key...}" matches the rest,
	// which may be empty. Any other segment must be equal. Required.
	Path string `json:"path"`
	// Name is the operation name, such as "repository.read". Required.
	Name string `json:"name"`
}

type routeClassifier struct{ routes []compiledRoute }

type compiledRoute struct {
	Route
	segments []string
}

// NewRouteClassifier returns a Classifier over a table of routes; the first
// route that matches names the request. The table is copied. It returns an
// error wrapping [ErrInvalidOption] for a route that could not match as
// written, such as a path that is not in normal form.
func NewRouteClassifier(routes []Route) (Classifier, error) {
	c := &routeClassifier{routes: make([]compiledRoute, 0, len(routes))}
	for i, r := range routes {
		compiled, err := compileRoute(r)
		if err != nil {
			return nil, fmt.Errorf("route %d: %w", i, err)
		}
		c.routes = append(c.routes, compiled)
	}
	return c, nil
}

func compileRoute(r Route) (compiledRoute, error) {
	c := compiledRoute{Route: r}
	host, wild := strings.CutPrefix(r.Host, "*.")
	a, err := parseAuthority(host, 1)
	if err != nil || a.string(a.port) != host || wild && a.ip {
		return c, fmt.Errorf("%w: host %q", ErrInvalidOption, r.Host)
	}
	if r.Method != "" && !validMethod(r.Method) {
		return c, fmt.Errorf("%w: method %q", ErrInvalidOption, r.Method)
	}
	if r.Name == "" {
		return c, fmt.Errorf("%w: no name", ErrInvalidOption)
	}
	if !strings.HasPrefix(r.Path, "/") {
		return c, fmt.Errorf("%w: path %q", ErrInvalidOption, r.Path)
	}
	c.segments = strings.Split(r.Path[1:], "/")
	seen := map[string]bool{}
	for i, s := range c.segments {
		key, isParam, rest := param(s)
		switch {
		case isParam && (key == "" || rest && i != len(c.segments)-1):
			return c, fmt.Errorf("%w: path segment %q", ErrInvalidOption, s)
		case isParam && seen[key]:
			return c, fmt.Errorf("%w: path key %q twice", ErrInvalidOption, key)
		case isParam:
			seen[key] = true
		default:
			t, err := parseTarget("/" + s)
			if err != nil || t.path != "/"+s || s == "" && i != len(c.segments)-1 {
				return c, fmt.Errorf("%w: path segment %q", ErrInvalidOption, s)
			}
		}
	}
	return c, nil
}

func param(segment string) (key string, isParam, rest bool) {
	key, isParam = strings.CutPrefix(segment, "{")
	if !isParam {
		return "", false, false
	}
	key, isParam = strings.CutSuffix(key, "}")
	if !isParam {
		return "", false, false
	}
	key, rest = strings.CutSuffix(key, "...")
	return key, true, rest
}

// Classify implements [Classifier].
func (c *routeClassifier) Classify(op Operation) (string, map[string]string, bool) {
	if op.Protocol != ProtocolHTTP || !strings.HasPrefix(op.Path, "/") {
		return "", nil, false
	}
	var def uint16
	switch op.Scheme {
	case "https":
		def = 443
	case "http":
		def = 80
	default:
		return "", nil, false
	}
	segments := strings.Split(op.Path[1:], "/")
	for i := range c.routes {
		r := &c.routes[i]
		port := r.Port
		if port == 0 {
			port = def
		}
		if op.Port != port || !matchHost(r.Host, op.Host) || r.Method != "" && r.Method != op.Method {
			continue
		}
		if resource, ok := matchPath(r.segments, segments); ok {
			return r.Name, resource, true
		}
	}
	return "", nil, false
}

func matchHost(pattern, host string) bool {
	suffix, wild := strings.CutPrefix(pattern, "*")
	if !wild {
		return pattern == host
	}
	label, found := strings.CutSuffix(host, suffix)
	return found && label != "" && !strings.Contains(label, ".")
}

func matchPath(pattern, path []string) (map[string]string, bool) {
	var resource map[string]string
	set := func(key, value string) bool {
		decoded, err := url.PathUnescape(value)
		if err != nil {
			return false
		}
		if resource == nil {
			resource = map[string]string{}
		}
		resource[key] = decoded
		return true
	}
	for i, p := range pattern {
		key, isParam, rest := param(p)
		if rest {
			// The segments before it must all be there.
			tail := ""
			if i < len(path) {
				tail = strings.Join(path[i:], "/")
			}
			ok := set(key, tail)
			return resource, ok
		}
		if i >= len(path) {
			return nil, false
		}
		switch {
		case isParam:
			if path[i] == "" || !set(key, path[i]) {
				return nil, false
			}
		case p != path[i]:
			return nil, false
		}
	}
	if len(path) != len(pattern) {
		return nil, false
	}
	return resource, true
}
