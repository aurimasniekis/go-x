package webapi

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/apperr"
	"github.com/aurimasniekis/go-x/auth/session"
)

const (
	// schemePrefix starts the name of every schema and security scheme, so
	// that they do not collide in a document an app combines with its own.
	schemePrefix = "Auth"
	sessionAuth  = schemePrefix + "Session"
)

// errUnsupportedType is what the schema generator returns for a type it has
// no rule for.
var errUnsupportedType = errors.New("webapi: no schema for type")

// object is a JSON object of the document.
type object = map[string]any

// OpenAPI returns an OpenAPI 3.1 document, as JSON, of the endpoints this
// configuration mounts under the prefix: the token endpoints only with
// [Config.Tokens], linking only with SSO and an [IdentityLinker]. The token
// and linking operations list 404 not_found all the same: one document may
// describe several instances, and one without the feature answers that.
//
// Operations and fields carry descriptions. Those of token lifetimes state
// the values of [WithTokenTTL], and the SSO ones name the sso_flow parameter
// only with [WithSSOFlowParam].
//
// The document has operation IDs starting with "auth", schema names starting
// with "Auth", the session cookie security scheme and the X-CSRF-Token
// header. It holds no examples and no MCP (x-mcp) extensions, so these routes
// are never turned into tools. Error statuses are those of the default problem writer.
//
// The document is built on each call. Serve it at a URL of its own; the API
// mounts none for it. The returned error is non-nil only if a document type
// cannot be described, which is a bug in this package.
func (a *API) OpenAPI() ([]byte, error) {
	s := schemas{}
	s.problem()
	paths := map[string]object{}
	routes := a.routes()
	for i := range routes {
		rt := &routes[i]
		op, err := a.operation(s, rt)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", rt.id, err)
		}
		p := a.set.prefix + rt.path
		if paths[p] == nil {
			paths[p] = object{}
		}
		paths[p][strings.ToLower(rt.method)] = op
	}
	a.fillTokenTTL(s)
	doc, err := json.Marshal(object{
		"openapi": "3.1.0",
		"info":    object{"title": "Sign-in API", "version": "1"},
		"paths":   paths,
		"components": object{
			"schemas": s,
			"securitySchemes": object{sessionAuth: object{
				"type": "apiKey", "in": "cookie", "name": a.cookie.FullName(),
				"description": "The session cookie set by a sign-in. Unsafe requests must also come from the app's own origin.",
			}},
		},
	})
	if err != nil {
		return nil, fmt.Errorf("webapi: encode OpenAPI document: %w", err)
	}
	return doc, nil
}

// fillTokenTTL puts the configured token lifetimes, in seconds, into the
// description of the field that asks for one.
func (a *API) fillTokenTTL(s schemas) {
	props, _ := s[schemePrefix+"IssueTokenRequest"]["properties"].(object)
	field, _ := props["expires_in"].(object)
	text, ok := field["description"].(string)
	if !ok {
		return // no token endpoints
	}
	seconds := func(d time.Duration) string { return strconv.FormatInt(int64(d/time.Second), 10) }
	field["description"] = strings.NewReplacer(
		"{default_ttl}", seconds(a.set.tokenTTL), "{max_ttl}", seconds(a.set.tokenMaxTTL),
	).Replace(text)
}

// operation describes one route.
func (a *API) operation(s schemas, rt *route) (object, error) {
	op := object{"operationId": rt.id, "summary": rt.summary, "tags": []string{"auth"}}
	if rt.description != "" {
		op["description"] = rt.description
	}
	signedIn := []object{{sessionAuth: []string{}}}
	switch rt.access {
	case accessPublic:
		op["security"] = []object{}
	case accessOptional:
		op["security"] = append([]object{{}}, signedIn...)
	case accessSession, accessFull:
		op["security"] = signedIn
	}
	if params := a.parameters(rt); len(params) > 0 {
		op["parameters"] = params
	}
	if rt.body != nil {
		ref, err := s.request(rt.body, rt.required)
		if err != nil {
			return nil, err
		}
		op["requestBody"] = object{"required": !rt.optionalBody, "content": content("application/json", ref)}
	}
	success := object{"description": http.StatusText(rt.status)}
	if rt.status == http.StatusSeeOther {
		headers := object{"Location": object{"schema": object{"type": "string"}}}
		if rt.retryAfter {
			headers["Retry-After"] = retryAfterHeader()
		}
		success["headers"] = headers
	}
	if rt.response != nil {
		schema, err := s.of(rt.response)
		if err != nil {
			return nil, err
		}
		success["content"] = content("application/json", schema)
	}
	responses := object{strconv.Itoa(rt.status): success}
	byStatus := map[int][]string{}
	for _, c := range rt.problemCodes() {
		status := Status(c)
		if status == 0 {
			status = apperr.HTTPStatus(c)
		}
		byStatus[status] = append(byStatus[status], string(c))
	}
	for status, codes := range byStatus {
		slices.Sort(codes)
		res := object{
			"description": "Problem code: " + strings.Join(slices.Compact(codes), ", "),
			"content":     content(apperr.ProblemMediaType, ref("Problem")),
		}
		if status == http.StatusTooManyRequests {
			res["headers"] = object{"Retry-After": retryAfterHeader()}
		}
		responses[strconv.Itoa(status)] = res
	}
	op["responses"] = responses
	return op, nil
}

func (a *API) parameters(rt *route) []object {
	var out []object
	param := func(name, in string, required bool, description string) {
		p := object{"name": name, "in": in, "required": required, "schema": object{"type": "string"}}
		if description != "" {
			p["description"] = description
		}
		out = append(out, p)
	}
	for seg := range strings.SplitSeq(rt.path, "/") {
		if name, ok := strings.CutPrefix(seg, "{"); ok {
			param(strings.TrimSuffix(name, "}"), "path", true, "")
		}
	}
	for _, q := range rt.query {
		param(q.name, "query", false, q.description)
	}
	if rt.method != http.MethodGet {
		// Needed whenever a session cookie is sent.
		param(session.DefaultCSRFHeader, "header", rt.access >= accessSession,
			"The csrf_token of the latest session response. Needed whenever the session cookie is sent.")
	}
	return out
}

// problemCodes are all the codes the route answers with.
func (rt *route) problemCodes() []apperr.Code {
	// Any route may meet a request that was canceled or ran out of time.
	codes := append([]apperr.Code{apperr.CodeInternal, apperr.CodeCanceled, apperr.CodeDeadlineExceeded}, rt.errors...)
	if rt.access >= accessSession {
		codes = append(codes, apperr.CodeUnauthenticated)
	}
	if rt.access == accessFull {
		codes = append(codes, apperr.CodeMFARequired)
	}
	if rt.method != http.MethodGet {
		codes = append(codes, CodeCSRFFailed)
	}
	if rt.body != nil {
		codes = append(codes, apperr.CodeInvalid, apperr.CodeForStatus(http.StatusUnsupportedMediaType))
	}
	return codes
}

func retryAfterHeader() object { return object{"schema": object{"type": "integer"}} }

func content(mediaType string, schema object) object {
	return object{mediaType: object{"schema": schema}}
}

func ref(name string) object {
	return object{"$ref": "#/components/schemas/" + schemePrefix + name}
}

// schemas collects the component schemas, built by reflection from the types
// the handlers encode and decode.
type schemas map[string]object

// of returns the schema of t; a struct becomes a component.
func (s schemas) of(t reflect.Type) (object, error) {
	switch {
	case t == reflect.TypeFor[time.Time]():
		return object{"type": "string", "format": "date-time"}, nil
	case t.Kind() == reflect.String:
		return object{"type": "string"}, nil
	case t.Kind() == reflect.Bool:
		return object{"type": "boolean"}, nil
	case t.Kind() == reflect.Int || t.Kind() == reflect.Int64:
		return object{"type": "integer"}, nil
	case t.Kind() == reflect.Slice:
		items, err := s.of(t.Elem())
		if err != nil {
			return nil, err
		}
		return object{"type": "array", "items": items}, nil
	case t.Kind() == reflect.Pointer:
		elem, err := s.of(t.Elem())
		if err != nil {
			return nil, err
		}
		if name, ok := elem["type"].(string); ok {
			elem = maps.Clone(elem)
			elem["type"] = []string{name, "null"}
			return elem, nil
		}
		return object{"anyOf": []object{elem, {"type": "null"}}}, nil
	case t.Kind() == reflect.Struct:
		name := schemePrefix + t.Name()
		if _, ok := s[name]; !ok {
			props, required, err := s.fields(t)
			if err != nil {
				return nil, err
			}
			s[name] = object{"type": "object", "properties": props, "required": required}
		}
		return ref(t.Name()), nil
	}
	return nil, fmt.Errorf("%w %s", errUnsupportedType, t)
}

// request returns the schema of a request body: no other fields, and only
// the given ones required.
func (s schemas) request(t reflect.Type, required []string) (object, error) {
	props, _, err := s.fields(t)
	if err != nil {
		return nil, err
	}
	o := object{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		o["required"] = required
	}
	s[schemePrefix+t.Name()] = o
	return ref(t.Name()), nil
}

// fields returns the properties of a struct and the names of those always
// present when it is encoded.
func (s schemas) fields(t reflect.Type) (props object, required []string, err error) {
	props, required = object{}, []string{}
	for _, f := range reflect.VisibleFields(t) {
		if f.Anonymous || !f.IsExported() {
			continue // an embedded struct's fields are listed on their own
		}
		name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
		omit := strings.Contains(opts, "omitempty") || strings.Contains(opts, "omitzero")
		ft := f.Type
		if omit && ft.Kind() == reflect.Pointer {
			ft = ft.Elem() // omitted rather than null
		}
		schema, err := s.of(ft)
		if err != nil {
			return nil, nil, err
		}
		// OpenAPI 3.0 ignores what stands next to a $ref, and a nullable
		// one becomes that when the document is downgraded.
		if doc := f.Tag.Get("doc"); doc != "" && schema["$ref"] == nil && schema["anyOf"] == nil {
			schema["description"] = doc
		}
		props[name] = schema
		if !omit {
			required = append(required, name)
		}
	}
	return props, required, nil
}

// problem adds the schema of the problem+json error body.
func (s schemas) problem() {
	str := object{"type": "string"}
	// FieldError holds strings only, which of always describes.
	fieldErr, _ := s.of(reflect.TypeFor[apperr.FieldError]())
	s[schemePrefix+"Problem"] = object{"type": "object", "properties": object{
		"type": str, "title": str, "status": object{"type": "integer"}, "detail": str, "instance": str,
		"code":   object{"type": "string", "description": "The problem code, one of those that the error response lists."},
		"errors": object{"type": "array", "items": fieldErr, "description": "The input fields that were refused, when the problem is about fields."},
	}}
}
