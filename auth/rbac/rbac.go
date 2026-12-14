package rbac

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/casbin/casbin/v2"
	"github.com/casbin/casbin/v2/model"
)

// Global is the domain whose grants apply in every domain.
const Global = "*"

// Wildcard in a [Permission] Object or Action matches any value.
const Wildcard = "*"

// Errors returned by this package; test with [errors.Is].
var errInvalidGrant = errors.New("rbac: invalid grant")

var (
	// ErrInvalidPolicy is returned by [New] when the [Policy] is malformed.
	ErrInvalidPolicy = errors.New("rbac: invalid policy")
	// ErrLoad is returned by [New] and [Engine.Reload] when the [GrantLoader] fails.
	ErrLoad = errors.New("rbac: load grants")
	// ErrBuild is returned by [New] and [Engine.Reload] when Casbin rejects the model or the policy built from
	// the grants. It indicates a bug in this package or in Casbin, not bad grant data (bad grants are ignored).
	ErrBuild = errors.New("rbac: build enforcer")
)

// modelText is the Casbin model: a request is (subject, domain, object, action); role permissions do not
// depend on the domain, the grant gives the domain scope, and a grant in "*" matches every domain.
const modelText = `
[request_definition]
r = sub, dom, obj, act

[policy_definition]
p = sub, obj, act

[role_definition]
g = _, _, _

[policy_effect]
e = some(where (p.eft == allow))

[matchers]
m = (g(r.sub, p.sub, r.dom) || g(r.sub, p.sub, "*")) && (p.obj == "*" || r.obj == p.obj) && (p.act == "*" || r.act == p.act)
`

// subjectPrefix and rolePrefix keep subjects and roles in separate namespaces inside Casbin, so a subject
// whose ID equals a role name never holds that role and role links never chain through a subject.
const (
	subjectPrefix = "s:"
	rolePrefix    = "r:"
)

// syntheticPrefix starts the names of the internal roles that carry narrowed and direct grants. [Policy]
// rejects role names that start with it, so a synthetic role never collides with a real one.
const syntheticPrefix = "#"

// Role names a set of permissions, for example "admin" or "viewer".
type Role string

// Permission is the right to perform Action on Object. Either field may be [Wildcard].
// The zero value is invalid.
type Permission struct {
	Object string `json:"object"`
	Action string `json:"action"`
}

// String renders the permission as "object:action".
func (p Permission) String() string { return p.Object + ":" + p.Action }

func (p Permission) valid() bool { return p.Object != "" && p.Action != "" }

// matches reports whether p, read as a pattern, includes want.
func (p Permission) matches(want Permission) bool {
	return (p.Object == Wildcard || p.Object == want.Object) && (p.Action == Wildcard || p.Action == want.Action)
}

// Policy defines which permissions each role has. It is defined in code, so it is versioned with the
// program. A Policy is a plain value; [New] copies it.
type Policy struct {
	// Roles maps every role to its permissions. A role without permissions is allowed.
	Roles map[Role][]Permission
	// Order lists roles from weakest to strongest. [Engine.HoldsRole] counts a stronger role as holding a
	// weaker one. Roles not listed (or an empty Order) only match themselves. Every entry must be a key of Roles.
	Order []Role
}

func (p Policy) validate() error {
	for role, perms := range p.Roles {
		if role == "" || strings.HasPrefix(string(role), syntheticPrefix) {
			return fmt.Errorf("%w: role name %q", ErrInvalidPolicy, role)
		}
		for _, perm := range perms {
			if !perm.valid() {
				return fmt.Errorf("%w: role %q has an empty object or action", ErrInvalidPolicy, role)
			}
		}
	}
	seen := map[Role]bool{}
	for _, r := range p.Order {
		if _, ok := p.Roles[r]; !ok || seen[r] {
			return fmt.Errorf("%w: order entry %q is unknown or repeated", ErrInvalidPolicy, r)
		}
		seen[r] = true
	}
	return nil
}

// atLeast reports whether have is want or listed after it in Order.
func (p Policy) atLeast(have, want Role) bool {
	if have == want {
		return true
	}
	h, w := slices.Index(p.Order, have), slices.Index(p.Order, want)
	return h >= 0 && w >= 0 && h > w
}

// Grant assigns a role, or permissions, to a subject in a domain.
//
//   - Role only (Narrowed false, no Permissions): the subject holds the whole role.
//   - Role, Narrowed true and Permissions: the subject holds only those permissions of the role (a narrowed
//     grant, for example an API token limited to part of its owner's role). Permissions is the complete
//     allowed set, and every entry must be one the role has; otherwise the grant is ignored. An empty
//     Permissions with Narrowed true grants nothing, so an empty [Cap] result never widens to the whole role.
//   - Permissions only (no Role, Narrowed false): the subject holds exactly those permissions (a direct
//     grant). It holds no role.
//
// Narrowed is explicit because a nil or empty Permissions slice cannot be told apart reliably after a round
// trip through JSON or a database. Permissions together with a Role but without Narrowed is a load error
// (ignored and logged, never widened), as is Narrowed without a Role.
//
// A grant with an unknown role, an empty subject or domain, or nothing to grant is ignored (and logged):
// bad data never widens access. Narrowed and direct grants are not roles: [Engine.RolesIn] and
// [Engine.HoldsRole] do not count them.
type Grant struct {
	Subject     string       `json:"subject"`
	Role        Role         `json:"role,omitempty"`
	Domain      string       `json:"domain"`
	Narrowed    bool         `json:"narrowed,omitempty"`
	Permissions []Permission `json:"permissions,omitempty"`
}

// GrantLoader reads every grant, typically from a database. Implementations must be safe to call from
// [Engine.Reload] at any time.
type GrantLoader interface {
	LoadGrants(ctx context.Context) ([]Grant, error)
}

// Option configures an [Engine].
type Option func(*Engine)

// WithLogger sets the logger for ignored grants and evaluation errors. A nil logger is ignored. By default the
// engine logs nothing.
func WithLogger(l *slog.Logger) Option {
	return func(e *Engine) {
		if l != nil {
			e.log = l
		}
	}
}

// Engine answers permission questions from a [Policy] and the grants a [GrantLoader] returns. Every question
// is answered from one immutable snapshot, so [Engine.Reload] swaps in new grants atomically: a concurrent
// question sees the old grants or the new ones, never a mix.
//
// An Engine must come from [New]; the zero value denies everything and returns empty results.
// An Engine is safe for concurrent use. Every error during evaluation is a denial.
type Engine struct {
	policy Policy
	loader GrantLoader
	log    *slog.Logger

	mu   sync.Mutex // serializes Reload
	snap atomic.Pointer[casbin.Enforcer]
}

// New builds an Engine and loads the grants once, with ctx passed to the loader. The loader may be nil: the engine then holds no grants.
// It returns [ErrInvalidPolicy] for a malformed policy and an error wrapping [ErrLoad] when loading fails.
func New(ctx context.Context, policy Policy, loader GrantLoader, opts ...Option) (*Engine, error) {
	if err := policy.validate(); err != nil {
		return nil, err
	}
	e := &Engine{policy: clonePolicy(policy), loader: loader, log: slog.New(slog.DiscardHandler)}
	for _, o := range opts {
		o(e)
	}
	if err := e.Reload(ctx); err != nil {
		return nil, err
	}
	return e, nil
}

func clonePolicy(p Policy) Policy {
	out := Policy{Roles: make(map[Role][]Permission, len(p.Roles)), Order: slices.Clone(p.Order)}
	for r, perms := range p.Roles {
		out.Roles[r] = slices.Clone(perms)
	}
	return out
}

// Reload re-reads every grant and swaps the result in atomically. If the loader fails, the previous grants
// stay in force and the error wraps [ErrLoad]. If Casbin rejects the built policy (not expected), the error
// wraps [ErrBuild] and the previous grants also stay. Call it after the grants changed. Concurrent calls are
// serialized.
func (e *Engine) Reload(ctx context.Context) error {
	e.mu.Lock()
	defer e.mu.Unlock()
	var grants []Grant
	if e.loader != nil {
		var err error
		if grants, err = e.loader.LoadGrants(ctx); err != nil {
			return fmt.Errorf("%w: %w", ErrLoad, err)
		}
	}
	enf, err := e.build(grants)
	if err != nil {
		return err
	}
	e.snap.Store(enf)
	return nil
}

func (e *Engine) build(grants []Grant) (*casbin.Enforcer, error) {
	m, err := model.NewModelFromString(modelText)
	if err != nil {
		return nil, fmt.Errorf("%w: model: %w", ErrBuild, err)
	}
	for role, perms := range e.policy.Roles {
		for _, p := range perms {
			if err := m.AddPolicy("p", "p", []string{rolePrefix + string(role), p.Object, p.Action}); err != nil {
				return nil, fmt.Errorf("%w: add policy: %w", ErrBuild, err)
			}
		}
	}
	synthetic := map[string]bool{}
	for _, g := range grants {
		name, perms, isSynthetic, err := e.resolve(g)
		if err != nil {
			e.log.Warn("rbac: ignoring grant", "subject", g.Subject, "domain", g.Domain, "role", string(g.Role), "error", err)
			continue
		}
		if isSynthetic && !synthetic[name] {
			synthetic[name] = true
			for _, p := range perms {
				if err := m.AddPolicy("p", "p", []string{rolePrefix + name, p.Object, p.Action}); err != nil {
					return nil, fmt.Errorf("%w: add policy: %w", ErrBuild, err)
				}
			}
		}
		if err := m.AddPolicy("g", "g", []string{subjectPrefix + g.Subject, rolePrefix + name, g.Domain}); err != nil {
			return nil, fmt.Errorf("%w: add grant: %w", ErrBuild, err)
		}
	}
	enf, err := casbin.NewEnforcer(m)
	if err != nil {
		return nil, fmt.Errorf("%w: enforcer: %w", ErrBuild, err)
	}
	if err := enf.BuildRoleLinks(); err != nil {
		return nil, fmt.Errorf("%w: role links: %w", ErrBuild, err)
	}
	return enf, nil
}

// resolve returns the Casbin role a grant is loaded as and, for narrowed and direct grants, the permissions
// of that synthetic role; synthetic is false for a whole-role grant.
func (e *Engine) resolve(g Grant) (name string, perms []Permission, synthetic bool, err error) {
	if g.Subject == "" || g.Domain == "" {
		return "", nil, false, fmt.Errorf("%w: empty subject or domain", errInvalidGrant)
	}
	switch {
	case g.Narrowed && g.Role == "":
		return "", nil, false, fmt.Errorf("%w: narrowed grant without a role", errInvalidGrant)
	case !g.Narrowed && g.Role != "" && len(g.Permissions) > 0:
		return "", nil, false, fmt.Errorf("%w: permissions with role %q need Narrowed", errInvalidGrant, g.Role)
	case !g.Narrowed && len(g.Permissions) == 0:
		if _, ok := e.policy.Roles[g.Role]; !ok {
			return "", nil, false, fmt.Errorf("%w: unknown role %q", errInvalidGrant, g.Role)
		}
		return string(g.Role), nil, false, nil
	}
	perms = canonical(g.Permissions)
	for _, p := range perms {
		if !p.valid() {
			return "", nil, false, fmt.Errorf("%w: permission with an empty object or action", errInvalidGrant)
		}
	}
	if g.Role != "" {
		have, ok := e.policy.Roles[g.Role]
		if !ok {
			return "", nil, false, fmt.Errorf("%w: unknown role %q", errInvalidGrant, g.Role)
		}
		if !Covers(have, perms) {
			return "", nil, false, fmt.Errorf("%w: permissions are not all held by role %q", errInvalidGrant, g.Role)
		}
	}
	// Quoting makes the name injective: distinct grants never share a synthetic role.
	var b strings.Builder
	b.WriteString(syntheticPrefix + strconv.Quote(string(g.Role)))
	for _, p := range perms {
		b.WriteString(" " + strconv.Quote(p.Object) + ":" + strconv.Quote(p.Action))
	}
	return b.String(), perms, true, nil
}

// canonical returns perms sorted and without duplicates.
func canonical(perms []Permission) []Permission {
	out := slices.Clone(perms)
	slices.SortFunc(out, func(a, b Permission) int {
		return cmp.Or(strings.Compare(a.Object, b.Object), strings.Compare(a.Action, b.Action))
	})
	return slices.Compact(out)
}

// Allowed reports whether subject may perform perm in domain: through a grant in that domain or in [Global].
// An empty subject or domain, or an invalid permission, is denied.
//
// A grant in [Global] ("*") applies in every specific domain: a subject with a viewer grant in "*" is a viewer
// in "team-a" too, and the effective permissions in a domain are the union of its grants there and in "*".
// The reverse does not hold: a grant in a specific domain never applies in "*" or in another domain, and
// asking about domain "*" itself only matches grants in "*".
func (e *Engine) Allowed(subject, domain string, perm Permission) bool {
	if subject == "" || domain == "" || !perm.valid() {
		return false
	}
	enf := e.snap.Load()
	if enf == nil {
		return false
	}
	ok, err := enf.Enforce(subjectPrefix+subject, domain, perm.Object, perm.Action)
	if err != nil {
		e.log.Error("rbac: enforce", "subject", subject, "domain", domain, "error", err)
		return false
	}
	return ok
}

// AllowedAll reports whether every subject may perform perm in domain. It returns false for an empty or nil
// subjects slice (an empty "every" is deliberately not a grant). Use it to
// authorize a token as both the token and the user who created it, so the token never exceeds its creator.
func (e *Engine) AllowedAll(subjects []string, domain string, perm Permission) bool {
	if len(subjects) == 0 {
		return false
	}
	for _, s := range subjects {
		if !e.Allowed(s, domain, perm) {
			return false
		}
	}
	return true
}

// grouping returns the grant rows (subject, role, domain) of subject.
func grouping(enf *casbin.Enforcer, subject string) [][]string {
	if enf == nil || subject == "" { // Casbin reads "" as a wildcard
		return nil
	}
	rows, err := enf.GetFilteredGroupingPolicy(0, subjectPrefix+subject)
	if err != nil {
		return nil
	}
	return rows
}

// Domains returns the domains in which subject holds any grant, [Global] first when present, then sorted.
func (e *Engine) Domains(subject string) []string {
	var out []string
	for _, r := range grouping(e.snap.Load(), subject) {
		if !slices.Contains(out, r[2]) {
			out = append(out, r[2])
		}
	}
	slices.SortFunc(out, func(a, b string) int {
		switch {
		case a == b:
			return 0
		case a == Global:
			return -1
		case b == Global:
			return 1
		}
		return strings.Compare(a, b)
	})
	return out
}

// RolesIn returns the sorted roles subject holds effectively in domain: grants in the domain plus grants in
// [Global]. Narrowed and direct grants are not roles and are left out.
func (e *Engine) RolesIn(subject, domain string) []Role {
	var out []Role
	for _, r := range grouping(e.snap.Load(), subject) {
		role := Role(strings.TrimPrefix(r[1], rolePrefix))
		if (r[2] == domain || r[2] == Global) && !strings.HasPrefix(string(role), syntheticPrefix) && !slices.Contains(out, role) {
			out = append(out, role)
		}
	}
	slices.Sort(out)
	return out
}

// HoldsRole reports whether every subject holds role, or a stronger one per [Policy.Order], in domain (a grant
// there or in [Global]). No subjects, an empty domain or an unknown role is a denial.
func (e *Engine) HoldsRole(subjects []string, domain string, role Role) bool {
	if len(subjects) == 0 || domain == "" {
		return false
	}
	if _, ok := e.policy.Roles[role]; !ok {
		return false
	}
	for _, s := range subjects {
		if s == "" || !slices.ContainsFunc(e.RolesIn(s, domain), func(have Role) bool { return e.policy.atLeast(have, role) }) {
			return false
		}
	}
	return true
}

// RolePermissions returns a copy of the permissions of role, or nil for an unknown role.
func (e *Engine) RolePermissions(role Role) []Permission {
	return slices.Clone(e.policy.Roles[role])
}

// Permissions returns the permissions subject holds in domain (grants there and in [Global], roles expanded,
// narrowed and direct grants included), sorted and without duplicates. Pass it to [Covers] and [Cap] to
// narrow a token's scope to its owner's.
func (e *Engine) Permissions(subject, domain string) []Permission {
	var out []Permission
	enf := e.snap.Load()
	if enf == nil {
		return nil
	}
	for _, r := range grouping(enf, subject) {
		if r[2] != domain && r[2] != Global {
			continue
		}
		rows, err := enf.GetFilteredPolicy(0, r[1])
		if err != nil {
			continue
		}
		for _, p := range rows {
			out = append(out, Permission{Object: p[1], Action: p[2]})
		}
	}
	return canonical(out)
}

// Covers reports whether the permissions in have include every permission in want. Wildcards in have match
// anything; a wildcard in want needs a matching wildcard in have. An empty want is covered.
func Covers(have, want []Permission) bool {
	for _, w := range want {
		if !slices.ContainsFunc(have, func(h Permission) bool { return h.matches(w) }) {
			return false
		}
	}
	return true
}

// Cap returns the permissions of have that limit allows: the intersection, sorted and without duplicates.
// A wildcard on one side yields the other side's value. Use it to narrow a requested token scope to what its
// creator holds. The result is always covered by both inputs. An empty intersection returns nil: store it
// as a [Grant] with Narrowed true, which grants nothing, never as a Grant without Narrowed.
func Cap(have, limit []Permission) []Permission {
	var out []Permission
	for _, h := range have {
		for _, l := range limit {
			obj, ok1 := meet(h.Object, l.Object)
			act, ok2 := meet(h.Action, l.Action)
			if ok1 && ok2 {
				out = append(out, Permission{Object: obj, Action: act})
			}
		}
	}
	return canonical(out)
}

// meet intersects two patterns, either of which may be [Wildcard].
func meet(a, b string) (string, bool) {
	switch {
	case a == Wildcard:
		return b, true
	case b == Wildcard, a == b:
		return a, true
	}
	return "", false
}
