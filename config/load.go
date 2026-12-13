package config

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"reflect"
	"slices"
	"strings"
)

// DefaultMaxFileSize is the default limit on the size of the YAML file, the
// .env file and each secret file: 1 MiB.
const DefaultMaxFileSize = 1 << 20

// Options are the inputs of [Load]. The zero value loads defaults only: no
// file, no environment, no flags.
type Options struct {
	// Path is the YAML file to read; "" reads none. A missing file is an
	// error (wrapping [fs.ErrNotExist]) unless FileOptional is set.
	Path string
	// FileOptional makes a missing Path file the same as no file.
	FileOptional bool

	// Prefix enables the environment layer: every key with a text form gets
	// the variable Prefix + KEY, the dotted key upper-cased with dots and
	// dashes turned into underscores ("http.addr" under "APP" is
	// APP_HTTP_ADDR). An env:"NAME" tag replaces the part after the prefix;
	// env:"-" leaves the key without a variable. A missing trailing "_" is
	// added. "" disables the environment layer.
	Prefix string
	// Dotenv is a .env file ([ParseDotenv]) read before the environment; ""
	// reads none, a missing file is skipped. Its variables count only where
	// the process environment does not have the same name; Load never
	// changes the process environment.
	Dotenv string

	// StrictEnv makes every variable with the prefix that no key uses an
	// error: a problem wrapping [ErrUnknownKey], naming the variable (never
	// its value) and its source, in the environment or the .env file. Names
	// in AllowEnv and names under ExcludeEnvPrefixes are not unknown. It
	// needs the whole environment, like [Loaded.UnknownEnv]: with LookupEnv
	// replaced and Environ nil nothing is checked. Without Prefix it has no
	// effect.
	StrictEnv bool
	// AllowEnv lists complete variable names with the prefix that are not
	// reported as unknown, in [Loaded.UnknownEnv] or by StrictEnv: variables
	// that belong to the program but not to the configuration, such as
	// "APP_CONFIG" naming the file. Names are exact and case-sensitive.
	AllowEnv []string
	// ExcludeEnvPrefixes lists name prefixes, written in full ("APP_AGENT_"),
	// whose variables are not reported as unknown either: they belong to
	// another program sharing Prefix. A variable that a key uses is still
	// read; exclusion only silences the unknown report.
	ExcludeEnvPrefixes []string

	// Defaults is a function func() T, with T the type given to [Load], that
	// returns defaults built in code. Its result is the starting value: a
	// field's default tag then fills only the fields the result left at their
	// zero value, so the function wins over tags, and the file, the
	// environment and flags win over both. Fields the function sets have the
	// source [LayerDefault]. nil uses default tags only. Any other type makes
	// Load return an error wrapping [ErrSchema].
	Defaults any

	// Flags maps dotted keys to raw flag values, in environment syntax. It is
	// the highest layer. [RegisterFlags] builds it from a [flag.FlagSet].
	// Secrets cannot be set by flags.
	Flags map[string]string

	// LookupEnv reads a variable. nil means [os.LookupEnv].
	LookupEnv func(name string) (string, bool)
	// Environ lists the environment as NAME=VALUE pairs, to report unknown
	// prefixed variables. nil means [os.Environ] when LookupEnv is nil too,
	// and no report when only LookupEnv is set.
	Environ func() []string
	// ReadFile reads the YAML, .env and secret files. An error that is not an
	// *fs.PathError never reaches a secret reference's error, which could
	// otherwise name the path. nil means the real file
	// system, reading at most MaxFileSize+1 bytes. An fs.FS's ReadFile
	// method (for example [testing/fstest.MapFS]) fits.
	ReadFile func(name string) ([]byte, error)
	// MaxFileSize limits each file read, in bytes; files larger than this
	// are refused with [ErrTooLarge]. 0 means [DefaultMaxFileSize]. The real
	// file system is read with a bound; a custom ReadFile returns the whole
	// file before the limit is checked, so it must bound its own reads.
	MaxFileSize int64
}

// Loaded is a loaded configuration and how it came to be.
type Loaded[T any] struct {
	// Config is the configuration.
	Config T
	// Sources maps every key (see [Fields]) to where its value came from.
	// Keys that no layer set have [LayerDefault].
	Sources map[string]Source
	// File is the YAML file that was read, or "" when none was.
	File string
	// Dotenv is the .env file that was read, or "" when none was.
	Dotenv string
	// UnknownEnv names (never values) the variables with the prefix, in the
	// environment or the .env file, that no key uses; usually typos. Sorted.
	UnknownEnv []string
}

// Load builds a configuration of type T, a struct, from these layers, each
// overriding the one before:
//
//  1. defaults: a field's default tag, in environment syntax, or its zero
//     value;
//  2. the YAML file [Options.Path], decoded strictly: unknown keys,
//     duplicate keys, values of the wrong type and a second document are
//     errors, and the file may be at most [Options.MaxFileSize] bytes;
//  3. environment variables under [Options.Prefix], from the process
//     environment or else the [Options.Dotenv] file; an empty value counts
//     as unset;
//  4. [Options.Flags].
//
// Keys come from yaml tags as yaml.v3 names them; desc tags document them.
// Lists and maps are replaced by a higher layer, not merged. A [Secret]
// field may be set from NAME, from NAME_FILE (the file's content without
// trailing newlines) or from a reference "file:<path>" or "env:<NAME>";
// in the YAML file only a reference is accepted. References are resolved
// last, only for the layer that won.
//
// When *T has a method Validate() error, Load calls it once everything else
// succeeded and reports what it returns: a [Problem] (with Key set, Load adds
// the value's Source), several joined with [errors.Join], or any error.
//
// Every problem found is reported together in one [*Error]. Load returns an
// error wrapping [ErrSchema], not an *Error, when T cannot be used. It is
// safe for concurrent use when the functions in opts are.
func Load[T any](opts Options) (*Loaded[T], error) {
	s, err := buildSchema(reflect.TypeFor[T](), opts.Prefix)
	if err != nil {
		return nil, err
	}
	out := &Loaded[T]{}
	l := newLoader(&opts, s)
	root := reflect.ValueOf(&out.Config).Elem()
	if opts.Defaults != nil {
		fn, ok := opts.Defaults.(func() T)
		if !ok || fn == nil {
			return nil, fmt.Errorf("%w: Options.Defaults must be a non-nil func() %s, got %T", ErrSchema, reflect.TypeFor[T](), opts.Defaults)
		}
		out.Config = fn()
	}
	l.load(root)
	if len(l.problems) == 0 {
		if v, ok := any(&out.Config).(interface{ Validate() error }); ok {
			if err := v.Validate(); err != nil {
				l.validation(err)
			}
		}
	}
	if len(l.problems) > 0 {
		return nil, &Error{Problems: l.problems, UnknownEnv: l.unknownEnv}
	}
	out.Sources, out.File, out.Dotenv, out.UnknownEnv = l.sources, l.file, l.dotenvPath, l.unknownEnv
	return out, nil
}

// loader holds the state of one Load call.
type loader struct {
	opts       *Options
	s          *schema
	lookup     func(string) (string, bool)
	max        int64
	dotenv     map[string]EnvVar
	sources    map[string]Source
	pending    []secretRef
	problems   []Problem
	unknownEnv []string
	unknownSrc []Source
	file       string
	dotenvPath string
}

// secretRef is a secret reference waiting to be resolved.
type secretRef struct {
	key    string
	target *Secret
	ref    string
	src    Source
}

func newLoader(opts *Options, s *schema) *loader {
	l := &loader{opts: opts, s: s, lookup: opts.LookupEnv, max: opts.MaxFileSize, sources: map[string]Source{}}
	if l.lookup == nil {
		l.lookup = os.LookupEnv
	}
	if l.max <= 0 {
		l.max = DefaultMaxFileSize
	}
	return l
}

func (l *loader) load(root reflect.Value) {
	for _, f := range l.s.fields {
		l.sources[f.Key] = Source{Layer: LayerDefault}
		if fv := root.FieldByIndex(f.index); f.Default != "" && fv.IsZero() {
			// Checked by buildSchema.
			_ = setString(fv, f.Default)
		}
	}
	if l.opts.Dotenv != "" {
		l.loadDotenv(l.opts.Dotenv)
	}
	if l.opts.Path != "" {
		l.loadFile(l.opts.Path, root)
	}
	if l.s.prefix != "" {
		for _, f := range l.s.fields {
			if f.Env != "" {
				l.applyEnv(f, root.FieldByIndex(f.index))
			}
		}
		l.unknownEnv = l.findUnknownEnv()
		if l.opts.StrictEnv {
			for _, u := range l.unknownSrc {
				l.fail(u, "", newError(ErrUnknownKey, nil, "unknown variable"))
			}
		}
	}
	for _, key := range slices.Sorted(maps.Keys(l.opts.Flags)) {
		l.applyFlag(key, l.opts.Flags[key], root)
	}
	for i := range l.pending {
		p := &l.pending[i]
		v, err := l.resolveRef(p.ref)
		if err != nil {
			l.fail(p.src, p.key, err)
			continue
		}
		*p.target = NewSecret(v)
	}
}

// errNotRegular is why a file is refused: configuration, .env and secret
// files must be regular files (a FIFO or device could block forever).
// Only secret files are held to it; the main file and .env may be a device
// or a pipe, such as /dev/stdin or a process substitution.
var errNotRegular = errors.New("not a regular file")

// maxProblems caps the problems one Load reports.
const maxProblems = 100

func (l *loader) fail(src Source, key string, err error) {
	switch {
	case len(l.problems) < maxProblems:
		l.problems = append(l.problems, Problem{Source: src, Key: key, Msg: err.Error(), Err: err})
	case len(l.problems) == maxProblems:
		l.problems = append(l.problems, Problem{Msg: "too many problems; the rest are not shown"})
	}
}

// read reads a file, refusing files larger than the limit. With regularOnly,
// anything but a regular file is refused with errNotRegular.
func (l *loader) read(name string, regularOnly bool) ([]byte, error) {
	var data []byte
	if l.opts.ReadFile != nil {
		b, err := l.opts.ReadFile(name)
		if err != nil {
			return nil, fmt.Errorf("read: %w", err)
		}
		data = b
	} else {
		// Stat first: opening a FIFO would block until a writer appears.
		if st, err := os.Stat(name); regularOnly && err == nil && !st.Mode().IsRegular() {
			return nil, &fs.PathError{Op: "read", Path: name, Err: errNotRegular}
		}
		f, err := os.Open(name)
		if err != nil {
			return nil, fmt.Errorf("read: %w", err)
		}
		defer func() { _ = f.Close() }()
		if st, err := f.Stat(); regularOnly && err == nil && !st.Mode().IsRegular() {
			return nil, &fs.PathError{Op: "read", Path: name, Err: errNotRegular}
		}
		data, err = io.ReadAll(io.LimitReader(f, l.max+1))
		if err != nil {
			return nil, fmt.Errorf("read: %w", err)
		}
	}
	if int64(len(data)) > l.max {
		return nil, newError(ErrTooLarge, nil, "%s is larger than %d bytes", name, l.max)
	}
	return data, nil
}

func (l *loader) loadDotenv(name string) {
	data, err := l.read(name, false)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	src := Source{Layer: LayerDotenv, Name: name}
	if err != nil {
		l.fail(src, "", err)
		return
	}
	vars, err := ParseDotenv(data)
	if err != nil {
		if de, ok := errors.AsType[*DotenvError](err); ok {
			src.Line = de.Line
		}
		l.fail(src, "", err)
		return
	}
	l.dotenvPath = name
	l.dotenv = make(map[string]EnvVar, len(vars))
	for _, v := range vars {
		l.dotenv[v.Name] = v
	}
}

func (l *loader) loadFile(name string, root reflect.Value) {
	data, err := l.read(name, false)
	if l.opts.FileOptional && errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		l.fail(Source{Layer: LayerFile, Name: name}, "", err)
		return
	}
	l.file = name
	l.decodeYAML(name, data, root)
}

// env returns a non-empty variable from the process environment, or else
// from the .env file, with its source. A variable present in the process
// environment hides the .env file's, even when empty.
func (l *loader) env(name string) (string, Source, bool) {
	if v, ok := l.lookup(name); ok {
		return v, Source{Layer: LayerEnv, Name: name}, v != ""
	}
	if v, ok := l.dotenv[name]; ok {
		return v.Value, Source{Layer: LayerDotenv, Name: name, Line: v.Line}, v.Value != ""
	}
	return "", Source{}, false
}

// lookupAny reads a variable for an env: reference.
func (l *loader) lookupAny(name string) (string, bool) {
	v, _, ok := l.env(name)
	return v, ok
}

func (l *loader) applyEnv(f *Field, v reflect.Value) {
	raw, src, ok := l.env(f.Env)
	if !f.Secret {
		if !ok {
			return
		}
		if err := setString(v, raw); err != nil {
			l.fail(src, f.Key, err)
			return
		}
		l.sources[f.Key] = src
		return
	}
	path, fsrc, fok := l.env(f.Env + "_FILE")
	switch {
	case ok && fok:
		l.fail(fsrc, f.Key, invalidf("set only one of %s and %s", f.Env, f.Env+"_FILE"))
	case fok:
		l.setSecret(f.Key, v, refFile+path, fsrc, true)
	case ok:
		l.setSecret(f.Key, v, raw, src, false)
	}
}

// setSecret sets a top-level secret key from a reference (resolved later)
// or, when inline is allowed and raw is not a reference, a literal. A higher
// layer replaces a lower layer's pending reference.
func (l *loader) setSecret(key string, v reflect.Value, raw string, src Source, forceRef bool) {
	l.pending = slices.DeleteFunc(l.pending, func(p secretRef) bool { return p.key == key })
	target := secretTarget(v)
	l.sources[key] = src
	if forceRef || isRef(raw) {
		l.pending = append(l.pending, secretRef{key: key, target: target, ref: raw, src: src})
		return
	}
	*target = NewSecret(raw)
}

// secretTarget returns the Secret that v (a Secret or *Secret) holds,
// allocating a nil pointer.
func secretTarget(v reflect.Value) *Secret {
	if v.Kind() == reflect.Pointer {
		if v.IsNil() {
			v.Set(reflect.New(v.Type().Elem()))
		}
		v = v.Elem()
	}
	s, _ := reflect.TypeAssert[*Secret](v.Addr())
	return s
}

func (l *loader) applyFlag(key, raw string, root reflect.Value) {
	src := Source{Layer: LayerFlag, Name: "--" + key}
	f, ok := l.s.byKey[key]
	switch {
	case !ok:
		l.fail(src, "", newError(ErrUnknownKey, nil, "no such flag"))
		return
	case f.Secret:
		l.fail(src, key, newError(ErrInlineSecret, nil, "a secret cannot be set by a flag"))
		return
	case !f.parses:
		l.fail(src, key, invalidf("%s cannot be set by a flag", f.Type))
		return
	}
	if err := setString(root.FieldByIndex(f.index), raw); err != nil {
		l.fail(src, key, err)
		return
	}
	l.sources[key] = src
}

// findUnknownEnv lists prefixed variables that no key uses and that are
// neither allowed nor excluded, and records their sources.
func (l *loader) findUnknownEnv() []string {
	environ := l.opts.Environ
	if environ == nil && l.opts.LookupEnv == nil {
		environ = os.Environ
	}
	seen := map[string]Source{}
	check := func(name string, src Source) {
		if !strings.HasPrefix(name, l.s.prefix) || slices.Contains(l.opts.AllowEnv, name) {
			return
		}
		if _, known := l.s.byEnv[name]; known {
			return
		}
		for _, p := range l.opts.ExcludeEnvPrefixes {
			if p != "" && strings.HasPrefix(name, p) {
				return
			}
		}
		seen[name] = src
	}
	for name, v := range l.dotenv {
		check(name, Source{Layer: LayerDotenv, Name: name, Line: v.Line})
	}
	if environ != nil {
		// The process environment hides a .env variable of the same name.
		for _, kv := range environ() {
			name, _, _ := strings.Cut(kv, "=")
			check(name, Source{Layer: LayerEnv, Name: name})
		}
	}
	if len(seen) == 0 {
		return nil
	}
	names := slices.Sorted(maps.Keys(seen))
	l.unknownSrc = make([]Source, len(names))
	for i, n := range names {
		l.unknownSrc[i] = seen[n]
	}
	return names
}

// validation adds what a Validate method returned.
func (l *loader) validation(err error) {
	switch e := err.(type) { //nolint:errorlint // flattening: only the error's own type matters here
	case Problem:
		if e.Source == (Source{}) && e.Key != "" {
			e.Source = l.sources[e.Key]
		}
		l.problems = append(l.problems, e)
	case *Error:
		for _, p := range e.Problems {
			l.validation(p)
		}
	case interface{ Unwrap() []error }:
		for _, child := range e.Unwrap() {
			if child != nil {
				l.validation(child)
			}
		}
	default:
		l.problems = append(l.problems, Problem{Msg: err.Error(), Err: err})
	}
}
