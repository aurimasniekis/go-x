package policy

import (
	"maps"
	"slices"
)

// JSONSchema returns the schema as a JSON Schema (2020-12) of the input, for
// editors. Required fields, closed objects, MaxItems, MaxLength and
// descriptions are kept; a sensitive value, and everything under it, has
// "x-sensitive": true. No examples or defaults are written. Errors wrap
// ErrInvalidSchema.
//
// It is an aid, not the check Evaluate makes. maxLength counts characters
// where the library counts bytes; a member that is null counts as absent for
// the library and is refused here; a time is "format": "date-time", which a
// validator may only annotate; and the limits of an engine are not in it.
func (s *Schema) JSONSchema() ([]byte, error) {
	c, err := s.clone("schema", 0)
	if err != nil {
		return nil, err
	}
	out := c.jsonSchema(false)
	out["$schema"] = jsonSchemaDialect
	return marshalSchema(out), nil
}

// jsonSchema writes a cloned schema.
func (s *Schema) jsonSchema(sensitive bool) map[string]any {
	out := map[string]any{}
	if s == nil {
		return out
	}
	sensitive = sensitive || s.Sensitive
	if sensitive {
		out["x-sensitive"] = true
	}
	if s.Description != "" {
		out["description"] = s.Description
	}
	if s.MaxLength > 0 && (s.Type == TypeString || s.Type == TypeAny) {
		out["maxLength"] = s.MaxLength
	}
	switch s.Type {
	case TypeString:
		out["type"] = "string"
	case TypeInt:
		out["type"] = "integer"
	case TypeFloat:
		out["type"] = "number"
	case TypeBool:
		out["type"] = "boolean"
	case TypeTime:
		out["type"], out["format"] = "string", "date-time"
	case TypeList:
		out["type"] = "array"
		if s.Items != nil {
			out["items"] = s.Items.jsonSchema(sensitive)
		}
		if s.MaxItems > 0 {
			out["maxItems"] = s.MaxItems
		}
	case TypeObject:
		out["type"] = "object"
		properties := map[string]any{}
		var required []string
		for _, name := range slices.Sorted(maps.Keys(s.Fields)) {
			f := s.Fields[name]
			properties[name] = f.jsonSchema(sensitive)
			if f.Required {
				required = append(required, name)
			}
		}
		if len(properties) > 0 {
			out["properties"] = properties
		}
		if required != nil {
			out["required"] = required
		}
		switch {
		case !s.Open:
			out["additionalProperties"] = false
		case s.Items != nil:
			out["additionalProperties"] = s.Items.jsonSchema(sensitive)
		}
	case TypeAny:
	}
	return out
}
