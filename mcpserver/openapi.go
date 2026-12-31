package mcpserver

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
)

// ErrInvalidDocument is returned, wrapped, by [FromOpenAPI] when the
// document is not an OpenAPI 3.x JSON document or an operation it exposes
// cannot become a tool.
var ErrInvalidDocument = errors.New("mcpserver: invalid OpenAPI document")

// The OpenAPI extensions [FromOpenAPI] reads on an operation.
const (
	// ExtClass marks an operation as a tool: "read", "write",
	// "destructive", "sensitive_read" or "excluded". The parameters and
	// request body of an excluded operation are not read (see
	// [FromOpenAPI]).
	ExtClass = "x-mcp-class"
	// ExtTool is the tool name; the default is the operationId in
	// snake_case.
	ExtTool = "x-mcp-tool"
	// ExtPermission is the [Tool.Permission] (optional); rename it with
	// [WithPermissionExtension].
	ExtPermission = "x-mcp-permission"
)

// Operation is what a classifier sees of an OpenAPI operation.
type Operation struct {
	// Method is the HTTP method in upper case.
	Method string
	// Path is the path template of the document, such as "/items/{id}".
	Path string
	// ID is the operationId.
	ID string
	// Summary and Description are the operation's texts.
	Summary, Description string
	// Tags are the operation's tags.
	Tags []string
	// Extensions holds the operation's "x-" members, decoded from JSON.
	Extensions map[string]any
}

// Classifier decides whether op becomes a tool. t is the tool drafted from
// the document and its extensions (Class is zero without x-mcp-class); the
// classifier may change any field and returns false to leave op out.
// A tool it keeps must have a Class and a Name.
type Classifier func(op Operation, t *Tool) bool

// OpenAPIOption configures [FromOpenAPI].
type OpenAPIOption func(*openAPIConfig)

type openAPIConfig struct {
	classify       Classifier
	headers        map[string]string
	optionalBodies bool
	flatBodies     bool
	permissionExt  string
}

// WithPermissionExtension reads [Tool.Permission] from the extension name,
// such as "x-required-permission", instead of [ExtPermission], for documents
// that already name the permission of each operation. It replaces the
// default, so x-mcp-permission is then ignored. An empty name keeps the
// default. [FromOpenAPI] returns an error wrapping [ErrInvalidOption] when
// name does not start with "x-" or is [ExtClass] or [ExtTool].
func WithPermissionExtension(name string) OpenAPIOption {
	return func(o *openAPIConfig) {
		if name != "" {
			o.permissionExt = name
		}
	}
}

// WithClassifier decides which operations become tools and how, instead of
// the default: every operation with an x-mcp-class extension, and no
// other. Use it for classification tables kept in code.
func WithClassifier(c Classifier) OpenAPIOption {
	return func(o *openAPIConfig) { o.classify = c }
}

// WithHeaderArgs sets which header parameters become arguments: a map from
// header name (any case) to argument name. Other header parameters, and all
// cookie parameters, are left out. The default is
// {"If-Match": "if_match", "Idempotency-Key": "idempotency_key"}.
func WithHeaderArgs(m map[string]string) OpenAPIOption {
	return func(o *openAPIConfig) { o.headers = maps.Clone(m) }
}

// WithOptionalBodies makes the "body" argument optional when the request
// body's schema requires no property, even if the document marks the body
// required, so a call with all defaults may leave it out. By default the
// body argument is required exactly when the document's requestBody is.
func WithOptionalBodies() OpenAPIOption {
	return func(o *openAPIConfig) { o.optionalBodies = true }
}

// WithFlatBodies offers the properties of an object request body as
// top-level arguments, so a model calls {"location":"home"} instead of
// {"body":{"location":"home"}}. A call sends the arguments that are not
// parameters as the JSON request body (see [Tool.FlatBody]).
//
// An operation is flattened when its body schema, after following a
// reference to #/components/schemas, is a plain object: type object with
// properties, additionalProperties absent or false, and no allOf, anyOf,
// oneOf, not, if, patternProperties or propertyNames. Descriptions, $defs
// and additionalProperties:false are kept; the properties the body requires
// are required when the document's requestBody is. Any other operation keeps
// the "body" argument, as does one whose body property has the name of a
// path, query or header argument. Neither is an error: flattening is
// chosen per operation, and [Tool.FlatBody] says which were flattened.
func WithFlatBodies() OpenAPIOption {
	return func(o *openAPIConfig) { o.flatBodies = true }
}

// operationKeys are the operation keys of a path item, in output order.
func operationKeys() []string {
	return []string{"get", "put", "post", "patch", "delete", "head", "options"}
}

// FromOpenAPI derives tools from an OpenAPI 3.x JSON document: one tool
// per operation that has an x-mcp-class extension, or that the
// [WithClassifier] callback keeps. Tools are sorted by name.
//
// The input schema of a tool is an object with one property per path,
// query and mapped header parameter (see [WithHeaderArgs]), and "body" for
// a JSON request body (application/json or any +json type). Schemas keep
// their keywords; component $refs become $defs in the tool's schema, and
// OpenAPI 3.0 "nullable" and boolean exclusiveMinimum/exclusiveMaximum are
// rewritten to JSON Schema 2020-12. Unknown properties are refused.
//
// An operation of class [ClassExcluded], from x-mcp-class or the classifier,
// is returned too, so that it can be listed; [New] leaves it out. Its
// parameters and request body are not read, so they cannot make the document
// fail, whether it is a multipart upload or has a $ref that does not resolve.
// Its tool has no InputSchema and no body, and its Params are only the
// placeholders of its path (unless the classifier set an InputSchema, which
// leaves the tool as the classifier made it). It still needs a unique name
// and a valid method and path.
//
// It returns an error wrapping [ErrInvalidDocument] when doc is not an
// OpenAPI 3.x JSON object, an extension has the wrong type, a $ref points
// outside the document's components, two arguments or two tools share a
// name, or an exposed operation's request body is not JSON. It returns an
// error wrapping [ErrInvalidOption] for an invalid
// [WithPermissionExtension].
func FromOpenAPI(doc []byte, opts ...OpenAPIOption) ([]Tool, error) {
	cfg := openAPIConfig{
		headers:       map[string]string{headerIfMatch: "if_match", "Idempotency-Key": "idempotency_key"},
		permissionExt: ExtPermission,
	}
	for _, o := range opts {
		o(&cfg)
	}
	if e := cfg.permissionExt; !strings.HasPrefix(e, "x-") || e == ExtClass || e == ExtTool {
		return nil, fmt.Errorf("%w: %q cannot be the permission extension", ErrInvalidOption, e)
	}
	var d map[string]any
	if err := json.Unmarshal(doc, &d); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidDocument, err)
	}
	version, _ := d["openapi"].(string)
	if !strings.HasPrefix(version, "3.") {
		return nil, fmt.Errorf("%w: openapi version %q is not 3.x", ErrInvalidDocument, version)
	}
	b := &builder{doc: d, cfg: cfg, legacy: strings.HasPrefix(version, "3.0")}
	paths, _ := d["paths"].(map[string]any)
	var tools []Tool
	names := map[string]string{}
	for _, path := range slices.Sorted(maps.Keys(paths)) {
		item, _ := paths[path].(map[string]any)
		for _, m := range operationKeys() {
			op, ok := item[m].(map[string]any)
			if !ok {
				continue
			}
			where := strings.ToUpper(m) + " " + path
			t, ok, err := b.tool(path, strings.ToUpper(m), item, op)
			if err != nil {
				return nil, fmt.Errorf("%s: %w", where, err)
			}
			if !ok {
				continue
			}
			if other, dup := names[t.Name]; dup {
				return nil, fmt.Errorf("%w: %s and %s are both tool %q", ErrInvalidDocument, other, where, t.Name)
			}
			names[t.Name] = where
			tools = append(tools, t)
		}
	}
	slices.SortFunc(tools, func(a, b Tool) int { return strings.Compare(a.Name, b.Name) })
	return tools, nil
}

type builder struct {
	doc    map[string]any
	cfg    openAPIConfig
	legacy bool // OpenAPI 3.0
}

// tool drafts the tool of one operation and reports whether it is kept.
func (b *builder) tool(path, method string, item, op map[string]any) (Tool, bool, error) {
	info := Operation{Method: method, Path: path, Extensions: map[string]any{}}
	info.ID, _ = op["operationId"].(string)
	info.Summary, _ = op["summary"].(string)
	info.Description, _ = op["description"].(string)
	for _, tag := range asSlice(op["tags"]) {
		if s, ok := tag.(string); ok {
			info.Tags = append(info.Tags, s)
		}
	}
	for k, v := range op {
		if strings.HasPrefix(k, "x-") {
			info.Extensions[k] = v
		}
	}
	t := Tool{
		Method:      method,
		Path:        path,
		Title:       strings.TrimSpace(info.Summary),
		Description: joinText(info.Summary, info.Description),
		Name:        snake(info.ID),
	}
	for ext, dst := range map[string]*string{ExtTool: &t.Name, b.cfg.permissionExt: &t.Permission} {
		if v, ok := op[ext]; ok {
			s, isStr := v.(string)
			if !isStr || s == "" {
				return Tool{}, false, fmt.Errorf("%w: %s must be a non-empty string", ErrInvalidDocument, ext)
			}
			*dst = s
		}
	}
	if v, ok := op[ExtClass]; ok {
		s, _ := v.(string)
		c, valid := ParseClass(s)
		if !valid {
			return Tool{}, false, fmt.Errorf("%w: %s is %v, not read, write, destructive, sensitive_read or excluded", ErrInvalidDocument, ExtClass, v)
		}
		t.Class = c
	}
	keep := t.Class != ""
	if b.cfg.classify != nil {
		keep = b.cfg.classify(info, &t)
	}
	if !keep {
		return Tool{}, false, nil
	}
	if t.Class == "" || t.Name == "" {
		return Tool{}, false, fmt.Errorf("%w: a tool needs a class and a name (x-mcp-tool or operationId)", ErrInvalidDocument)
	}
	switch {
	case t.InputSchema != nil: // the classifier's own
	case t.Class == ClassExcluded:
		// Never offered, so parameters and body are not read: what cannot
		// be a tool argument must not fail the document.
		t.Params, t.Body, t.BodyType, t.FlatBody = pathOnlyParams(t.Path), false, "", false
	default:
		schema, params, body, err := b.input(item, op)
		if err != nil {
			return Tool{}, false, err
		}
		t.InputSchema, t.Params, t.Body, t.BodyType, t.FlatBody = schema, params, body.present, body.typ, body.flat
	}
	if err := t.check(); err != nil {
		return Tool{}, false, fmt.Errorf("%w: %w", ErrInvalidDocument, err)
	}
	return t, true, nil
}

// pathOnlyParams maps the placeholders of path, which is all a tool needs to
// pass [Tool.check]. A malformed path gives none; check reports it.
func pathOnlyParams(path string) []Param {
	names, err := pathPlaceholders(path)
	if err != nil {
		return nil
	}
	var params []Param
	for _, name := range slices.Sorted(maps.Keys(names)) {
		params = append(params, Param{Name: name, In: InPath})
	}
	return params
}

// bodyInfo is what an operation's request body turned into.
type bodyInfo struct {
	present bool
	typ     string // the Content-Type, "" for application/json
	flat    bool   // the properties are top-level arguments
}

// input builds the input schema and parameter mapping of an operation.
func (b *builder) input(item, op map[string]any) (*jsonschema.Schema, []Param, bodyInfo, error) {
	refs := map[string]bool{}
	props := map[string]any{}
	var required []string
	var params []Param
	for _, p := range b.parameters(item, op) {
		name, _ := p["name"].(string)
		in, _ := p["in"].(string)
		param := Param{Name: name, In: in}
		switch in {
		case InPath, InQuery:
		case InHeader:
			arg := b.headerArg(name)
			if arg == "" {
				continue
			}
			param = Param{Name: arg, In: InHeader, Header: name}
		default:
			continue
		}
		if param.Name == "" {
			return nil, nil, bodyInfo{}, fmt.Errorf("%w: a parameter has no name", ErrInvalidDocument)
		}
		if _, dup := props[param.Name]; dup {
			return nil, nil, bodyInfo{}, fmt.Errorf("%w: two arguments are named %q", ErrInvalidDocument, param.Name)
		}
		sch, _ := p["schema"].(map[string]any)
		if sch == nil {
			sch = map[string]any{"type": "string"}
		}
		rewritten, err := b.rewrite(sch, refs)
		if err != nil {
			return nil, nil, bodyInfo{}, err
		}
		m, _ := rewritten.(map[string]any)
		if desc, ok := p["description"].(string); ok && desc != "" {
			m["description"] = desc
		}
		props[param.Name] = m
		params = append(params, param)
		if req, _ := p["required"].(bool); req || in == InPath {
			required = append(required, param.Name)
		}
	}
	hasBody, bodyType, flat := false, "", false
	if rb := b.deref(op["requestBody"]); rb != nil {
		content, _ := rb["content"].(map[string]any)
		bodyType = jsonType(content)
		if bodyType == "" {
			return nil, nil, bodyInfo{}, fmt.Errorf("%w: the request body has no JSON content type", ErrInvalidDocument)
		}
		if _, dup := props[bodyArg]; dup {
			return nil, nil, bodyInfo{}, fmt.Errorf("%w: a parameter is named %q", ErrInvalidDocument, bodyArg)
		}
		media, _ := content[bodyType].(map[string]any)
		sch, _ := media["schema"].(map[string]any)
		if sch == nil {
			sch = map[string]any{}
		}
		hasBody = true
		req, _ := rb["required"].(bool)
		if flatSrc := b.flatSource(sch, props); b.cfg.flatBodies && flatSrc != nil {
			flat = true
			flatProps, _ := flatSrc["properties"].(map[string]any)
			for _, name := range slices.Sorted(maps.Keys(flatProps)) {
				r, err := b.rewrite(flatProps[name], refs)
				if err != nil {
					return nil, nil, bodyInfo{}, err
				}
				props[name] = r
			}
			if req {
				for _, n := range asSlice(flatSrc["required"]) {
					if name, ok := n.(string); ok {
						required = append(required, name)
					}
				}
			}
		} else {
			rewritten, err := b.rewrite(sch, refs)
			if err != nil {
				return nil, nil, bodyInfo{}, err
			}
			bodySchema, _ := rewritten.(map[string]any)
			if desc, ok := rb["description"].(string); ok && desc != "" {
				bodySchema["description"] = desc
			}
			props[bodyArg] = bodySchema
			if req && (!b.cfg.optionalBodies || b.requiresSomething(sch)) {
				required = append(required, bodyArg)
			}
		}
		if bodyType == "application/json" {
			bodyType = ""
		}
	}
	schema := map[string]any{"type": "object", "properties": props, "additionalProperties": false}
	if len(required) > 0 {
		schema["required"] = required
	}
	defs, err := b.defs(refs)
	if err != nil {
		return nil, nil, bodyInfo{}, err
	}
	if len(defs) > 0 {
		schema["$defs"] = defs
	}
	raw, err := json.Marshal(schema)
	if err != nil {
		return nil, nil, bodyInfo{}, fmt.Errorf("%w: input schema: %w", ErrInvalidDocument, err)
	}
	var s jsonschema.Schema
	if err := json.Unmarshal(raw, &s); err != nil {
		return nil, nil, bodyInfo{}, fmt.Errorf("%w: input schema: %w", ErrInvalidDocument, err)
	}
	return &s, params, bodyInfo{present: hasBody, typ: bodyType, flat: flat}, nil
}

// parameters merges path-level and operation-level parameters; the
// operation's win for the same name and location.
func (b *builder) parameters(item, op map[string]any) []map[string]any {
	var out []map[string]any
	index := map[string]int{}
	for _, list := range []any{item["parameters"], op["parameters"]} {
		for _, raw := range asSlice(list) {
			p := b.deref(raw)
			if p == nil {
				continue
			}
			name, _ := p["name"].(string)
			in, _ := p["in"].(string)
			key := in + "\x00" + name
			if i, ok := index[key]; ok {
				out[i] = p
				continue
			}
			index[key] = len(out)
			out = append(out, p)
		}
	}
	return out
}

// headerArg returns the argument name of header parameter name, or "".
func (b *builder) headerArg(name string) string {
	for h, arg := range b.cfg.headers {
		if strings.EqualFold(h, name) {
			return arg
		}
	}
	return ""
}

// deref follows a local $ref of a parameter or request body.
func (b *builder) deref(v any) map[string]any {
	m, _ := v.(map[string]any)
	for range 8 { // a chain of refs, bounded
		ref, ok := m["$ref"].(string)
		if !ok {
			return m
		}
		m, _ = b.pointer(ref).(map[string]any)
	}
	return m
}

// pointer resolves a local JSON pointer such as "#/components/schemas/X".
func (b *builder) pointer(ref string) any {
	rest, ok := strings.CutPrefix(ref, "#/")
	if !ok {
		return nil
	}
	var cur any = b.doc
	for part := range strings.SplitSeq(rest, "/") {
		part = strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		cur = m[part]
	}
	return cur
}

const schemaRef = "#/components/schemas/"

// rewrite copies a schema, pointing component refs at $defs (recorded in
// refs) and turning OpenAPI 3.0 forms into JSON Schema 2020-12.
func (b *builder) rewrite(v any, refs map[string]bool) (any, error) {
	switch x := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(x))
		for k, val := range x {
			if k == "$ref" {
				s, _ := val.(string)
				name, ok := strings.CutPrefix(s, schemaRef)
				if !ok || name == "" || strings.Contains(name, "/") {
					return nil, fmt.Errorf("%w: $ref %q does not point at #/components/schemas", ErrInvalidDocument, s)
				}
				refs[name] = true
				out[k] = "#/$defs/" + name
				continue
			}
			r, err := b.rewrite(val, refs)
			if err != nil {
				return nil, err
			}
			out[k] = r
		}
		if b.legacy {
			legacy(out)
		}
		return out, nil
	case []any:
		out := make([]any, len(x))
		for i, e := range x {
			r, err := b.rewrite(e, refs)
			if err != nil {
				return nil, err
			}
			out[i] = r
		}
		return out, nil
	}
	return v, nil
}

// legacy rewrites OpenAPI 3.0 keywords of one schema object in place.
func legacy(s map[string]any) {
	if n, ok := s["nullable"].(bool); ok {
		delete(s, "nullable")
		if t, isStr := s["type"].(string); n && isStr {
			s["type"] = []any{t, "null"}
		}
	}
	for _, kw := range [][2]string{{"exclusiveMinimum", "minimum"}, {"exclusiveMaximum", "maximum"}} {
		if e, ok := s[kw[0]].(bool); ok {
			delete(s, kw[0])
			if bound, has := s[kw[1]]; e && has {
				s[kw[0]] = bound
				delete(s, kw[1])
			}
		}
	}
}

// defs collects the component schemas named in refs and those they refer
// to.
func (b *builder) defs(refs map[string]bool) (map[string]any, error) {
	out := map[string]any{}
	pending := slices.Sorted(maps.Keys(refs))
	for len(pending) > 0 {
		name := pending[0]
		pending = pending[1:]
		if _, done := out[name]; done {
			continue
		}
		src := b.pointer(schemaRef + name)
		if src == nil {
			return nil, fmt.Errorf("%w: $ref to the missing schema %q", ErrInvalidDocument, name)
		}
		found := map[string]bool{}
		r, err := b.rewrite(src, found)
		if err != nil {
			return nil, err
		}
		out[name] = r
		for _, n := range slices.Sorted(maps.Keys(found)) {
			if _, done := out[n]; !done {
				pending = append(pending, n)
			}
		}
	}
	return out, nil
}

// flatSource returns the object schema of a request body that can become
// top-level arguments, or nil: sch, once a reference to a component schema
// is followed, must be a plain object with properties, none named like an
// argument in taken.
func (b *builder) flatSource(sch map[string]any, taken map[string]any) map[string]any {
	for range 8 {
		ref, ok := sch["$ref"].(string)
		if !ok {
			break
		}
		if len(sch) > 1 {
			return nil // siblings of a $ref are not merged
		}
		sch, _ = b.pointer(ref).(map[string]any)
	}
	if sch == nil {
		return nil
	}
	if _, isRef := sch["$ref"]; isRef {
		return nil
	}
	if t, _ := sch["type"].(string); t != "object" {
		return nil
	}
	if n, _ := sch["nullable"].(bool); n {
		return nil
	}
	if ap, has := sch["additionalProperties"]; has && ap != false {
		return nil
	}
	for _, kw := range []string{"allOf", "anyOf", "oneOf", "not", "if", "then", "else", "patternProperties", "propertyNames", "unevaluatedProperties", "dependentSchemas"} {
		if _, has := sch[kw]; has {
			return nil
		}
	}
	props, _ := sch["properties"].(map[string]any)
	if len(props) == 0 {
		return nil
	}
	for name := range props {
		if _, clash := taken[name]; clash {
			return nil
		}
	}
	return sch
}

// requiresSomething reports whether a body schema requires a property or
// is not a plain object.
func (b *builder) requiresSomething(sch map[string]any) bool {
	for range 8 {
		ref, ok := sch["$ref"].(string)
		if !ok {
			break
		}
		sch, _ = b.pointer(ref).(map[string]any)
	}
	if sch == nil {
		return false
	}
	if t, ok := sch["type"].(string); ok && t != "object" {
		return true
	}
	return len(asSlice(sch["required"])) > 0
}

// jsonType picks the JSON media type of a request body's content.
func jsonType(content map[string]any) string {
	if _, ok := content["application/json"]; ok {
		return "application/json"
	}
	for _, k := range slices.Sorted(maps.Keys(content)) {
		mt, _, _ := strings.Cut(k, ";")
		if strings.HasSuffix(strings.TrimSpace(mt), "+json") {
			return k
		}
	}
	return ""
}

func asSlice(v any) []any {
	s, _ := v.([]any)
	return s
}

// joinText joins a summary and a description into one text.
func joinText(summary, desc string) string {
	summary, desc = strings.TrimSpace(summary), strings.TrimSpace(desc)
	switch {
	case summary == "":
		return desc
	case desc == "" || desc == summary:
		return summary
	}
	if !strings.HasSuffix(summary, ".") {
		summary += "."
	}
	return summary + " " + desc
}

// snake turns an operationId such as "listItems" or "get-item" into
// "list_items" or "get_item".
func snake(id string) string {
	var b strings.Builder
	prevLower := false
	for _, r := range id {
		switch {
		case r >= 'A' && r <= 'Z':
			if prevLower {
				b.WriteByte('_')
			}
			b.WriteRune(r + ('a' - 'A'))
			prevLower = false
		case r >= 'a' && r <= 'z' || r >= '0' && r <= '9':
			b.WriteRune(r)
			prevLower = true
		default:
			if b.Len() > 0 && prevLower {
				b.WriteByte('_')
			}
			prevLower = false
		}
	}
	return strings.TrimSuffix(b.String(), "_")
}
