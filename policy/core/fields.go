package policy

import (
	"fmt"
	"reflect"
	"slices"
	"strconv"
	"strings"
)

// field is one JSON member of a struct type.
type field struct {
	name        string
	index       []int
	typ         reflect.Type
	required    bool
	omitEmpty   bool
	omitZero    bool
	sensitive   bool
	maxLength   int
	maxItems    int
	description string
}

// structFields lists the members of t as encoding/json names them: embedded
// structs are flattened and the shallowest field of a name wins. Two at the
// same depth are an error.
func structFields(t reflect.Type) ([]field, error) {
	var all []field
	var walk func(t reflect.Type, index []int, depth int, sensitive bool) error
	walk = func(t reflect.Type, index []int, depth int, sensitive bool) error {
		if depth > maxSchemaDepth {
			return fmt.Errorf("%w: %s embeds itself", ErrInvalidSchema, t)
		}
		for i := range t.NumField() {
			sf := t.Field(i)
			tag := sf.Tag.Get("json")
			if tag == "-" {
				continue
			}
			name, opts, _ := strings.Cut(tag, ",")
			at := append(slices.Clip(index), i)
			if sf.Anonymous && name == "" {
				e := sf.Type
				if e.Kind() == reflect.Pointer {
					e = e.Elem()
				}
				if e.Kind() == reflect.Struct {
					secret := sensitive
					// The members are flattened, so only a tag that applies
					// to each of them has a meaning here.
					switch tag := sf.Tag.Get("policy"); tag {
					case "":
					case "sensitive":
						secret = true
					default:
						return fmt.Errorf("%w: %s.%s: an embedded struct only takes the sensitive tag", ErrInvalidSchema, t, sf.Name)
					}
					if err := walk(e, at, depth+1, secret); err != nil {
						return err
					}
					continue
				}
			}
			if !sf.IsExported() {
				continue
			}
			if name == "" {
				name = sf.Name
			}
			f := field{name: name, index: at, typ: sf.Type, sensitive: sensitive, description: sf.Tag.Get("policydoc")}
			for o := range strings.SplitSeq(opts, ",") {
				switch o {
				case "omitempty":
					f.omitEmpty = true
				case "omitzero":
					f.omitZero = true
				case "string":
					return fmt.Errorf("%w: %s.%s: the string option is not supported", ErrInvalidSchema, t, sf.Name)
				}
			}
			f.required = sf.Type.Kind() != reflect.Pointer && !f.omitEmpty && !f.omitZero
			for o := range strings.SplitSeq(sf.Tag.Get("policy"), ",") {
				key, val, _ := strings.Cut(o, "=")
				switch key {
				case "":
				case "required":
					f.required = true
				case "optional":
					f.required = false
				case "sensitive":
					f.sensitive = true
				case "max":
					n, err := strconv.Atoi(val)
					if err != nil || n <= 0 {
						return fmt.Errorf("%w: %s.%s: max needs a positive number", ErrInvalidSchema, t, sf.Name)
					}
					f.maxLength = n
				case "items":
					n, err := strconv.Atoi(val)
					if err != nil || n <= 0 {
						return fmt.Errorf("%w: %s.%s: items needs a positive number", ErrInvalidSchema, t, sf.Name)
					}
					f.maxItems = n
				default:
					return fmt.Errorf("%w: %s.%s: unknown policy tag %q", ErrInvalidSchema, t, sf.Name, key)
				}
			}
			all = append(all, f)
		}
		return nil
	}
	if err := walk(t, nil, 0, false); err != nil {
		return nil, err
	}
	best := map[string]int{}
	tied := map[string]bool{}
	for i, f := range all {
		j, ok := best[f.name]
		switch {
		case !ok || len(f.index) < len(all[j].index):
			best[f.name] = i
			tied[f.name] = false
		case len(f.index) == len(all[j].index):
			tied[f.name] = true
		}
	}
	out := make([]field, 0, len(best))
	for i, f := range all {
		if best[f.name] != i {
			continue
		}
		if tied[f.name] {
			return nil, fmt.Errorf("%w: %s has two fields named %q", ErrInvalidSchema, t, f.name)
		}
		out = append(out, f)
	}
	return out, nil
}
