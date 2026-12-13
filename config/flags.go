package config

import (
	"flag"
	"fmt"
	"reflect"
)

// RegisterFlags defines one flag on fs for every key of T that has a text
// form and is not a secret, named by its dotted key (-http.addr), with the
// desc tag, the default and the environment variable under prefix in its
// usage text. It returns the map to pass as [Options.Flags]: after fs.Parse
// it holds the raw values of the flags that were set. Values are checked as
// they are set, so fs reports a malformed value itself.
//
// It returns an error wrapping [ErrSchema] when T cannot be used, or an
// error when fs already has a flag with one of the names; then it defines
// no flags.
func RegisterFlags[T any](fs *flag.FlagSet, prefix string) (map[string]string, error) {
	s, err := buildSchema(reflect.TypeFor[T](), prefix)
	if err != nil {
		return nil, err
	}
	for _, f := range s.fields {
		if flaggable(f) && fs.Lookup(f.Key) != nil {
			return nil, fmt.Errorf("%w: -%s", errFlagDefined, f.Key)
		}
	}
	values := map[string]string{}
	for _, f := range s.fields {
		if !flaggable(f) {
			continue
		}
		usage := f.Description
		if f.Default != "" {
			usage += " (default " + f.Default + ")"
		}
		if f.Env != "" {
			usage += " [$" + f.Env + "]"
		}
		isBool := f.typ.Kind() == reflect.Bool || f.typ.Kind() == reflect.Pointer && f.typ.Elem().Kind() == reflect.Bool
		fs.Var(&flagValue{values: values, key: f.Key, typ: f.typ, isBool: isBool}, f.Key, usage)
	}
	return values, nil
}

func flaggable(f *Field) bool { return f.parses && !f.Secret }

// flagValue is a flag.Value that records the raw value under its key.
type flagValue struct {
	values map[string]string
	key    string
	typ    reflect.Type
	isBool bool
}

// String returns the raw value set, or "".
func (v *flagValue) String() string {
	if v == nil || v.values == nil {
		return ""
	}
	return v.values[v.key]
}

// Set checks s against the key's type and records it.
func (v *flagValue) Set(s string) error {
	if err := setString(reflect.New(v.typ).Elem(), s); err != nil {
		return err
	}
	v.values[v.key] = s
	return nil
}

// IsBoolFlag reports whether the flag may be given without a value.
func (v *flagValue) IsBoolFlag() bool { return v.isBool }
