package settings

import (
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"slices"
	"strconv"
	"strings"
)

// problems collects validation problems in the order they are found.
type problems struct {
	errs []error
}

// add records err at path p.
func (ps *problems) add(p string, err error) {
	ps.errs = append(ps.errs, &ValidationError{Path: p, Err: err})
}

// addf records a problem at path p that wraps sentinel.
func (ps *problems) addf(p string, sentinel error, format string, args ...any) {
	ps.add(p, fmt.Errorf("%w: %s", sentinel, fmt.Sprintf(format, args...)))
}

// extract removes the problems whose error match accepts and returns
// them, in order.
func (ps *problems) extract(match func(error) bool) []*ValidationError {
	var out []*ValidationError
	kept := ps.errs[:0]
	for _, e := range ps.errs {
		var v *ValidationError
		if errors.As(e, &v) && match(v.Err) {
			out = append(out, v)
			continue
		}
		kept = append(kept, e)
	}
	ps.errs = kept
	return out
}

// err returns the problems joined, or nil.
func (ps *problems) err() error {
	return errors.Join(ps.errs...)
}

// field returns the path of the child name of parent.
func field(parent, name string) string {
	if parent == "" && plainName(name) {
		return name
	}
	if !plainName(name) {
		return parent + "[" + strconv.Quote(name) + "]"
	}
	return parent + "." + name
}

// plainName reports whether name can follow a '.' in a path: it is not
// empty and holds only letters, digits, '_', '-', '$', ':' and '@'.
func plainName(name string) bool {
	if name == "" {
		return false
	}
	for _, r := range name {
		if !isAlnum(r) && !strings.ContainsRune("_-$:@", r) {
			return false
		}
	}
	return true
}

// index returns the path of element i of parent.
func index(parent string, i int) string {
	return parent + "[" + strconv.Itoa(i) + "]"
}

// checkExtra reports Extra keys that duplicate a typed key (ErrConflict)
// and, when known is not nil, keys that known rejects (ErrUnknownKey).
func checkExtra(ps *problems, p string, extra map[string]json.RawMessage, typed []string, known func(string) bool) {
	for _, k := range sortedKeys(extra) {
		switch {
		case slices.Contains(typed, k):
			ps.addf(field(p, k), ErrConflict, "key %q is a typed field; set the field instead of Extra", k)
		case known != nil && !known(k):
			ps.addf(field(p, k), ErrUnknownKey, "%q", k)
		}
		if !json.Valid(extra[k]) {
			ps.addf(field(p, k), ErrSyntax, "Extra value is not valid JSON")
		}
	}
}

// checkEnv reports environment names that are empty, hold '=' or NUL.
func checkEnv(ps *problems, p string, env map[string]string) {
	for _, k := range sortedKeys(env) {
		if k == "" || strings.ContainsAny(k, "=\x00") {
			ps.addf(field(p, k), ErrInvalid, "environment variable name %q is empty or holds '=' or NUL", k)
		}
		if strings.ContainsRune(env[k], 0) {
			ps.addf(field(p, k), ErrInvalid, "environment variable value holds NUL")
		}
	}
}

// checkNames reports names that fail ok, and duplicates.
func checkNames(ps *problems, p string, names []string, what string, ok func(string) bool) {
	seen := map[string]bool{}
	for i, n := range names {
		if !ok(n) {
			ps.addf(index(p, i), ErrInvalid, "invalid %s name %q", what, n)
		}
		if seen[n] {
			ps.addf(index(p, i), ErrConflict, "duplicate %s name %q", what, n)
		}
		seen[n] = true
	}
}

// mcpNameOK reports whether s is a valid MCP server name:
// letters, digits, '_' and '-'.
func mcpNameOK(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if !isAlnum(r) && r != '_' && r != '-' {
			return false
		}
	}
	return true
}

// isAlnum reports whether r is an ASCII letter or digit.
func isAlnum(r rune) bool {
	return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9'
}

// sortedKeys returns m's keys in order.
func sortedKeys[K ~string, V any](m map[K]V) []K {
	keys := make([]K, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// validRelPath reports whether p is a clean relative slash path that
// stays inside its root: not empty or ".", no "..", no leading '/', no
// backslash or NUL.
func validRelPath(p string) bool {
	return p != "" && p != "." && path.Clean(p) == p && !path.IsAbs(p) &&
		p != ".." && !strings.HasPrefix(p, "../") && !strings.ContainsAny(p, "\\\x00")
}

// validAbsPath reports whether p is a clean absolute slash path.
func validAbsPath(p string) bool {
	return path.IsAbs(p) && path.Clean(p) == p && !strings.ContainsAny(p, "\x00")
}

// fileNameOK reports whether s is usable as one file name: a valid
// relative path without '/', not starting with '-'.
func fileNameOK(s string) bool {
	return validRelPath(s) && !strings.Contains(s, "/") && !strings.HasPrefix(s, "-")
}
