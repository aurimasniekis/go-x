package trust

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strconv"
	"strings"
	"unicode"
)

// Errors returned by [Prepare] and [Plan.Write].
var (
	// ErrInvalidInput reports a directory, file or variable that cannot be used.
	ErrInvalidInput = errors.New("trust: invalid input")
	// ErrConflict reports two adapters that want different things under one name.
	ErrConflict = errors.New("trust: adapters conflict")
	// ErrForbiddenVariable reports an adapter that sets a variable which turns
	// certificate verification off.
	ErrForbiddenVariable = errors.New("trust: variable turns verification off")
)

// forbidden reports whether a variable, in any case, turns verification off or
// weakens it.
func forbidden(name string) bool {
	switch strings.ToUpper(name) {
	case "NODE_TLS_REJECT_UNAUTHORIZED", "NPM_CONFIG_STRICT_SSL", "YARN_STRICT_SSL", "YARN_ENABLE_STRICT_SSL",
		"GIT_SSL_NO_VERIFY", "PYTHONHTTPSVERIFY", "PIP_TRUSTED_HOST", "UV_INSECURE_HOST", "CONDA_SSL_VERIFY",
		"CURL_INSECURE", "SSL_NO_VERIFY", "GOINSECURE", "DENO_TLS_CA_STORE", "CARGO_HTTP_CHECK_REVOKE",
		"PERL_LWP_SSL_VERIFY_HOSTNAME", "BUNDLE_SSL_VERIFY_MODE":
		return true
	}
	return false
}

// Plan is the merged result of several adapters.
type Plan struct {
	Files    []File            // sorted by name
	Env      map[string]string // only what is to be set
	Overlays []Overlay
	Warnings []string
	Digest   string // identifies Files, Env and Overlays
}

// Prepare runs the adapters and merges what they want. It does no I/O. Without
// adapters the plan is empty; pass Defaults()... for the built-in ones.
//
// in.Full and in.Extra must both hold certificates; the managed roots of
// in.Extra are added to in.Full if they are missing there. Warnings says if
// in.Full then holds nothing but them, and it names each variable of in.Env that
// can turn verification off or change it. The Path of an overlay, and its Anchor
// unless empty, must be clean absolute paths of letters, digits and "._-+/". in.Dir must be a
// clean absolute slash path without spaces, quotes or backslashes.
//
// A variable that is present in in.Env, even if empty, belongs to the user: the
// plan does not set it and Warnings names it. The exception is a value that
// keeps the user's and appends to it after a space, as the java adapter does
// with JAVA_TOOL_OPTIONS; an empty JAVA_TOOL_OPTIONS is replaced.
//
// It returns [ErrEmptyBundle], [ErrInvalidInput], [ErrConflict],
// [ErrForbiddenVariable], [ErrPrivateKey] for a file that holds a private key in
// PEM form, or the error of an adapter.
func Prepare(in Input, adapters ...Adapter) (Plan, error) {
	if in.Full.Len() == 0 || in.Extra.Len() == 0 {
		return Plan{}, fmt.Errorf("%w: Full and Extra need certificates", ErrEmptyBundle)
	}
	if err := checkDir(in.Dir); err != nil {
		return Plan{}, err
	}
	in.Full = in.Full.With(in.Extra)

	var plan Plan
	warn := func(w string) {
		if !slices.Contains(plan.Warnings, w) {
			plan.Warnings = append(plan.Warnings, w)
		}
	}
	if n := in.Full.Skipped(); n > 0 {
		warn(fmt.Sprintf("%d certificates of the image's bundle could not be read or are not CA certificates, and are left out", n))
	}
	if in.Full.Len() == in.Extra.Len() { // in.Full holds all of in.Extra
		warn("Full holds no root beyond Extra: programs whose setting replaces the defaults trust only the managed CA")
	}
	for _, name := range slices.Sorted(maps.Keys(in.Env)) {
		if forbidden(name) {
			warn(name + " is set by the user: it can turn certificate verification off or change it")
		}
	}
	files := map[string]File{}
	env := map[string]string{}
	for _, a := range adapters {
		if a == nil {
			return Plan{}, fmt.Errorf("%w: nil adapter", ErrInvalidInput)
		}
		own := in
		own.Env = maps.Clone(in.Env)
		own.Overlays = slices.Clone(in.Overlays)
		res, err := a.Adapt(own)
		if err != nil {
			return Plan{}, fmt.Errorf("trust: adapter %s: %w", a.Name(), err)
		}
		for _, f := range res.Files {
			if err := addFile(files, f); err != nil {
				return Plan{}, fmt.Errorf("trust: adapter %s: %w", a.Name(), err)
			}
		}
		// Sorted, so that warnings and errors do not depend on map order.
		for _, name := range slices.Sorted(maps.Keys(res.Env)) {
			value := res.Env[name]
			if err := checkVariable(name, value); err != nil {
				return Plan{}, fmt.Errorf("trust: adapter %s: %w", a.Name(), err)
			}
			if user, set := in.Env[name]; set && !keeps(name, user, value) {
				warn(fmt.Sprintf("%s: %s is set by the user; left as is", a.Name(), name))
				continue
			}
			if old, ok := env[name]; ok && old != value {
				return Plan{}, fmt.Errorf("%w: adapter %s: variable %s", ErrConflict, a.Name(), name)
			}
			env[name] = value
		}
		for _, o := range res.Overlays {
			if !cleanPath(o.Path) || o.Anchor != "" && !cleanPath(o.Anchor) {
				return Plan{}, fmt.Errorf("%w: adapter %s: overlay path %s", ErrInvalidInput, a.Name(), strconv.Quote(o.Path))
			}
			i := slices.IndexFunc(plan.Overlays, func(p Overlay) bool { return p.Path == o.Path })
			switch {
			case i < 0:
				plan.Overlays = append(plan.Overlays, o)
			case plan.Overlays[i] != o:
				return Plan{}, fmt.Errorf("%w: adapter %s: overlay %s", ErrConflict, a.Name(), strconv.Quote(o.Path))
			}
		}
		for _, w := range res.Warnings {
			warn(w)
		}
	}
	for _, o := range plan.Overlays {
		if _, ok := files[o.File]; !ok {
			return Plan{}, fmt.Errorf("%w: overlay names a file that no adapter writes", ErrInvalidInput)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(files)) {
		plan.Files = append(plan.Files, files[name])
	}
	if len(env) > 0 {
		plan.Env = env
	}
	plan.Digest = plan.digest()
	return plan, nil
}

// cleanPath reports whether p can go into a mount specification.
func cleanPath(p string) bool {
	return len(p) > 1 && p[0] == '/' && fs.ValidPath(p[1:]) && plainPath(p[1:])
}

// keeps reports whether value still holds what the user set.
func keeps(name, user, value string) bool {
	if user == "" {
		return name == javaOptions
	}
	return value == user || strings.HasPrefix(value, user+" ")
}

func addFile(files map[string]File, f File) error {
	if err := checkFileName(f.Name); err != nil {
		return err
	}
	if privateKeyMarker.Match(f.Data) {
		return fmt.Errorf("%w: file %s", ErrPrivateKey, strconv.Quote(f.Name))
	}
	if old, ok := files[f.Name]; ok && (old.Mode != f.Mode || !bytes.Equal(old.Data, f.Data)) {
		return fmt.Errorf("%w: file %s", ErrConflict, strconv.Quote(f.Name))
	}
	f.Data = bytes.Clone(f.Data)
	files[f.Name] = f
	return nil
}

func checkFileName(name string) error {
	if name == "" || strings.HasPrefix(name, ".") || strings.ContainsAny(name, "/\\\x00") || !fs.ValidPath(name) {
		return fmt.Errorf("%w: file name %s", ErrInvalidInput, strconv.Quote(name))
	}
	return nil
}

func checkDir(dir string) error {
	bad := func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) || strings.ContainsRune(`"'\`, r) }
	clean := dir == "/" || strings.HasPrefix(dir, "/") && fs.ValidPath(dir[1:])
	if !clean || strings.IndexFunc(dir, bad) >= 0 {
		return fmt.Errorf("%w: directory %s", ErrInvalidInput, strconv.Quote(dir))
	}
	return nil
}

// checkVariable checks a variable of an adapter. The value is not put into the
// error: it may hold the user's.
func checkVariable(name, value string) error {
	if name == "" || strings.ContainsAny(name, "=\x00") || strings.ContainsRune(value, 0) {
		return fmt.Errorf("%w: variable %s", ErrInvalidInput, strconv.Quote(name))
	}
	if forbidden(name) {
		return fmt.Errorf("%w: %s", ErrForbiddenVariable, name)
	}
	return nil
}

func (p Plan) digest() string {
	h := sha256.New()
	field := func(s string) { writeField(h.Write, []byte(s)) }
	field(strconv.Itoa(len(p.Files)))
	for _, f := range p.Files {
		field(f.Name)
		field(f.Mode.String())
		field(string(f.Data))
	}
	field(strconv.Itoa(len(p.Env)))
	for _, name := range slices.Sorted(maps.Keys(p.Env)) {
		field(name)
		field(p.Env[name])
	}
	for _, o := range p.Overlays {
		field(o.Path)
		field(o.Anchor)
		field(o.File)
	}
	return hex.EncodeToString(h.Sum(nil))
}
