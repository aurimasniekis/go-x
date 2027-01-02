package egress

import (
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"

	gateway "github.com/aurimasniekis/go-x/gateway/core"
)

// headerTerms is what the header obligations of one kind ask for together. It
// is keyed by the folded name, so that the result does not depend on the order
// the obligations came in.
type headerTerms struct {
	set    map[string]header
	remove map[string]string // folded name to the spelling used
}

type header struct{ name, value string }

// add takes one headers.request or headers.response obligation in.
func (h *headerTerms) add(p map[string]any) error {
	set, remove, err := headerParameters(p)
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(set)) {
		if err := h.setOne(name, set[name]); err != nil {
			return err
		}
	}
	for _, name := range remove {
		if err := h.removeOne(name); err != nil {
			return err
		}
	}
	return nil
}

func (h *headerTerms) setOne(name, value string) error {
	key := headerKey(name)
	switch {
	case !validHeaderName(name):
		return fmt.Errorf("%w: %q is not a header name", errObligation, name)
	case fixedHeader(key):
		return fmt.Errorf("%w: the header %q cannot be changed", errObligation, name)
	case secretHeader(key):
		return fmt.Errorf("%w: the header %q looks like a credential, which only %s may attach",
			errObligation, name, ObligationCredential)
	case !validHeaderValue(value):
		return fmt.Errorf("%w: the value of the header %q has control characters", errObligation, name)
	}
	if _, ok := h.remove[key]; ok {
		return fmt.Errorf("%w: the header %q is both set and removed", errObligation, name)
	}
	spelled := http.CanonicalHeaderKey(name)
	old, ok := h.set[key]
	if ok && old.value != value {
		return fmt.Errorf("%w: two different values for the header %q", errObligation, name)
	}
	if ok {
		spelled = min(spelled, old.name)
	}
	if h.set == nil {
		h.set = map[string]header{}
	}
	h.set[key] = header{spelled, value}
	return nil
}

func (h *headerTerms) removeOne(name string) error {
	key := headerKey(name)
	switch {
	case !validHeaderName(name):
		return fmt.Errorf("%w: %q is not a header name", errObligation, name)
	case fixedHeader(key):
		return fmt.Errorf("%w: the header %q cannot be changed", errObligation, name)
	}
	if _, ok := h.set[key]; ok {
		return fmt.Errorf("%w: the header %q is both set and removed", errObligation, name)
	}
	spelled := http.CanonicalHeaderKey(name)
	if old, ok := h.remove[key]; ok {
		spelled = min(spelled, old)
	}
	if h.remove == nil {
		h.remove = map[string]string{}
	}
	h.remove[key] = spelled
	return nil
}

func (h *headerTerms) empty() bool { return len(h.set) == 0 && len(h.remove) == 0 }

// transform returns what the gateway carries out, in new maps.
func (h *headerTerms) transform() gateway.HeaderTransform {
	var t gateway.HeaderTransform
	for _, v := range h.set {
		if t.Set == nil {
			t.Set = map[string]string{}
		}
		t.Set[v.name] = v.value
	}
	if len(h.remove) > 0 {
		t.Remove = slices.Sorted(maps.Values(h.remove))
	}
	return t
}

// parameters is the transform as an approver sees it.
func (h *headerTerms) parameters() map[string]any {
	t := h.transform()
	return map[string]any{"set": t.Set, "remove": t.Remove}
}

// touches reports whether one of the folded names is set or removed.
func (h *headerTerms) touches(keys ...string) bool {
	return slices.ContainsFunc(keys, func(key string) bool {
		_, set := h.set[key]
		_, removed := h.remove[key]
		return set || removed
	})
}

// headerParameters reads {set: {name: value}, remove: [name]}.
func headerParameters(p map[string]any) (set map[string]string, remove []string, err error) {
	bad := func(key string) error { return fmt.Errorf("%w: bad parameter %q", errObligation, key) }
	set = map[string]string{}
	for key, value := range p {
		switch key {
		case "set":
			values, ok := value.(map[string]any)
			if !ok {
				return nil, nil, bad(key)
			}
			for name, v := range values {
				s, ok := v.(string)
				if !ok {
					return nil, nil, bad(key)
				}
				set[name] = s
			}
		case "remove":
			names, ok := value.([]any)
			if !ok {
				return nil, nil, bad(key)
			}
			for _, v := range names {
				s, ok := v.(string)
				if !ok {
					return nil, nil, bad(key)
				}
				remove = append(remove, s)
			}
		default:
			return nil, nil, bad(key)
		}
	}
	if len(set) == 0 && len(remove) == 0 {
		return nil, nil, fmt.Errorf("%w: neither set nor remove", errObligation)
	}
	return set, remove, nil
}

// The names below are those gateway/core refuses in a transform, so that rules
// that name one do not compile instead of refusing every request.

// headerKey folds the spellings that servers treat as one name.
func headerKey(name string) string { return strings.ReplaceAll(strings.ToLower(name), "_", "-") }

// fixedHeader reports a header no transform may touch.
func fixedHeader(key string) bool {
	switch key {
	// Hop by hop, framing.
	case "connection", "keep-alive", "proxy-connection", "te", "trailer", "transfer-encoding", "upgrade",
		"http2-settings", "content-length", "content-encoding", "content-range", "expect",
		// Credentials.
		"authorization", "cookie", "cookie2", "set-cookie", "set-cookie2", "authentication-info",
		"x-api-key", "api-key", "x-auth-token", "private-token", "x-goog-api-key",
		// Another host, method or path; proxies.
		"host", "forwarded", "x-real-ip", "x-host", "via", "x-http-method-override", "x-http-method",
		"x-method-override", "x-http-path-override", "x-original-url", "x-original-uri",
		"x-original-method", "x-original-host", "x-rewrite-url", "alt-svc":
		return true
	}
	return strings.HasPrefix(key, "proxy-") || strings.HasPrefix(key, "x-forwarded-") ||
		strings.HasPrefix(key, "sec-websocket-")
}

// secretHeader reports a name that says its value is a secret. It is a guard
// against mistakes: a secret under another name is not recognized.
func secretHeader(key string) bool {
	squeezed := strings.ReplaceAll(key, "-", "")
	for _, word := range []string{
		"token", "secret", "password", "passwd", "passphrase", "apikey", "accesskey", "subscriptionkey",
		"credential", "authorization", "cookie", "jwt", "bearer",
	} {
		if strings.Contains(squeezed, word) {
			return true
		}
	}
	return false
}

// validHeaderName reports a token of RFC 9110.
func validHeaderName(name string) bool {
	if name == "" {
		return false
	}
	for i := range len(name) {
		switch c := name[i]; {
		case 'a' <= c && c <= 'z', 'A' <= c && c <= 'Z', '0' <= c && c <= '9':
		case strings.IndexByte("!#$%&'*+-.^_`|~", c) >= 0:
		default:
			return false
		}
	}
	return true
}

// validHeaderValue reports a value without control characters but tabs.
func validHeaderValue(value string) bool {
	for i := range len(value) {
		if c := value[i]; c < ' ' && c != '\t' || c == 0x7f {
			return false
		}
	}
	return true
}
