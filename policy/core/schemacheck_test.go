// A checker of the part of JSON Schema that this module writes. It refuses a
// keyword it does not know, so that a test cannot pass by ignoring one.

package policy_test

import (
	"encoding/json/v2"
	"fmt"
	"math"
	"regexp"
	"slices"
	"strconv"
	"unicode/utf8"
)

// validate returns the ways data differs from schema.
func validate(schema, data []byte) []string {
	var s map[string]any
	var v any
	if err := json.Unmarshal(schema, &s); err != nil {
		return []string{"schema: " + err.Error()}
	}
	if err := json.Unmarshal(data, &v); err != nil {
		return []string{"data: " + err.Error()}
	}
	var out []string
	check(s, v, "", &out)
	return out
}

func isOfType(kind string, v any) bool {
	switch x := v.(type) {
	case nil:
		return kind == "null"
	case bool:
		return kind == "boolean"
	case float64:
		return kind == "number" || kind == "integer" && x == math.Trunc(x)
	case string:
		return kind == "string"
	case []any:
		return kind == "array"
	case map[string]any:
		return kind == "object"
	default:
		return false
	}
}

func check(s map[string]any, v any, at string, out *[]string) {
	fail := func(format string, args ...any) { *out = append(*out, at+": "+fmt.Sprintf(format, args...)) }
	child := func(schema, value any, name string) {
		if m, ok := schema.(map[string]any); ok {
			check(m, value, at+"/"+name, out)
		}
	}
	for key, want := range s {
		number, _ := want.(float64)
		text, _ := want.(string)
		list, _ := want.([]any)
		object, isMap := v.(map[string]any)
		array, isList := v.([]any)
		str, isString := v.(string)
		switch key {
		case "$schema", "title", "description", "format", "x-sensitive", "additionalProperties":
		case "type":
			if !isOfType(text, v) {
				fail("not of type %s", text)
			}
		case "not":
			var inner []string
			if m, ok := want.(map[string]any); ok {
				check(m, v, at, &inner)
				if len(inner) == 0 {
					fail("matches what it must not")
				}
			}
		case "const":
			if v != want {
				fail("is not %v", want)
			}
		case "enum":
			if !slices.Contains(list, v) {
				fail("is not one of %v", list)
			}
		case "pattern":
			if isString && !regexp.MustCompile(text).MatchString(str) {
				fail("does not match %s", text)
			}
		case "minLength":
			if isString && utf8.RuneCountInString(str) < int(number) {
				fail("too short")
			}
		case "maxLength":
			if isString && utf8.RuneCountInString(str) > int(number) {
				fail("too long")
			}
		case "minItems":
			if isList && len(array) < int(number) {
				fail("too few items")
			}
		case "maxItems":
			if isList && len(array) > int(number) {
				fail("too many items")
			}
		case "items":
			for i, e := range array {
				child(want, e, strconv.Itoa(i))
			}
		case "properties":
			properties, _ := want.(map[string]any)
			for name, e := range object {
				child(properties[name], e, name)
			}
		case "required":
			for _, name := range list {
				if n, _ := name.(string); isMap && object[n] == nil {
					if _, present := object[n]; !present {
						fail("%s is required", n)
					}
				}
			}
		default:
			fail("unknown keyword %s", key)
		}
	}
	more, ok := s["additionalProperties"]
	object, isMap := v.(map[string]any)
	if !ok || !isMap {
		return
	}
	properties, _ := s["properties"].(map[string]any)
	for name, e := range object {
		if _, declared := properties[name]; declared {
			continue
		}
		if more == false {
			fail("unknown member %s", name)
		}
		child(more, e, name)
	}
}
