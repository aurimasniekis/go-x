package humakit

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"github.com/aurimasniekis/go-x/apperr"
)

// RequireRules adds a middleware to api that looks up the rule of every
// request's operation by its operation ID in rules and calls check with it
// before the handler runs. An operation without a rule is refused with a 403
// problem and never reaches its handler, so a forgotten rule fails closed.
// When check returns an error, the request is answered with [Problem] of it
// and the handler does not run.
//
// R is the application's rule type: an authorization requirement, a scope, a
// quota class. rules is read on every request and must not be modified after
// RequireRules returns. Use [MissingRules] at start-up to find operations
// without a rule before serving.
func RequireRules[R any](api huma.API, rules map[string]R, check func(ctx huma.Context, rule R) error) {
	api.UseMiddleware(func(ctx huma.Context, next func(huma.Context)) {
		rule, ok := rules[ctx.Operation().OperationID]
		if !ok {
			writeProblem(ctx, Problem(apperr.New(apperr.CodeForbidden, "this operation is not available")))
			return
		}
		if check != nil {
			if err := check(ctx, rule); err != nil {
				writeProblem(ctx, Problem(err))
				return
			}
		}
		next(ctx)
	})
}

// MissingRules returns, sorted, the IDs of the operations registered on api
// that have no entry in rules. Call it after registering every operation; a
// non-empty result means [RequireRules] would refuse them.
func MissingRules[R any](api huma.API, rules map[string]R) []string {
	var missing []string
	for _, item := range api.OpenAPI().Paths {
		for _, op := range []*huma.Operation{item.Get, item.Put, item.Post, item.Delete, item.Options, item.Head, item.Patch, item.Trace} {
			if op == nil {
				continue
			}
			if _, ok := rules[op.OperationID]; !ok {
				missing = append(missing, op.OperationID)
			}
		}
	}
	slices.Sort(missing)
	return missing
}

// writeProblem answers the request with p from middleware, where huma's own
// error writing is not at hand.
func writeProblem(ctx huma.Context, p *ProblemError) {
	for k, vs := range p.headers {
		for _, v := range vs {
			ctx.AppendHeader(k, v)
		}
	}
	ctx.SetHeader("Content-Type", p.ContentType(""))
	ctx.SetStatus(p.Status)
	_ = json.NewEncoder(ctx.BodyWriter()).Encode(p)
}

// NewSchemaNamer returns a schema namer for [huma.NewMapRegistry] that
// prefixes the name of a type with the capitalized name of its package, so
// audit.Record and recording.Record become AuditRecord and RecordingRecord
// instead of colliding. Types of the packages whose import paths are listed
// in local, of humakit itself and of the universe (no package) keep huma's
// default name, as do names that already start with the prefix.
func NewSchemaNamer(local ...string) func(t reflect.Type, hint string) string {
	local = append([]string{reflect.TypeFor[Page[int]]().PkgPath()}, local...)
	return func(t reflect.Type, hint string) string {
		name := huma.DefaultSchemaNamer(t, hint)
		for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array || t.Kind() == reflect.Map {
			t = t.Elem()
		}
		pkg := t.PkgPath()
		if pkg == "" || t.Name() == "" || slices.Contains(local, pkg) {
			return name
		}
		base := pkg[strings.LastIndex(pkg, "/")+1:]
		if isMajorVersion(base) {
			// "github.com/x/huma/v2" is package huma.
			rest := strings.TrimSuffix(pkg, "/"+base)
			base = rest[strings.LastIndex(rest, "/")+1:]
		}
		prefix := strings.ToUpper(base[:1]) + base[1:]
		if strings.HasPrefix(name, prefix) {
			return name
		}
		return prefix + name
	}
}

// isMajorVersion reports whether s is a module major-version path element
// such as "v2".
func isMajorVersion(s string) bool {
	if len(s) < 2 || s[0] != 'v' {
		return false
	}
	for _, r := range s[1:] {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// SchemaNamer is [NewSchemaNamer] with no local packages: every named type
// outside humakit gets its package prefix.
func SchemaNamer(t reflect.Type, hint string) string { return NewSchemaNamer()(t, hint) }
