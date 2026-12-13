package config

import (
	"fmt"
	"reflect"
	"strings"
	"time"

	"go.yaml.in/yaml/v3"
)

// ExampleYAML returns an example YAML file for T: every key in declaration
// order with its desc tag as a comment and its default (or zero) value.
// Secrets are commented out with a reference placeholder, since a secret
// cannot be written in the file. Loading the result gives the defaults
// back. It returns an error wrapping [ErrSchema] when T cannot be used.
func ExampleYAML[T any]() ([]byte, error) {
	s, err := buildSchema(reflect.TypeFor[T](), "")
	if err != nil {
		return nil, err
	}
	v := reflect.New(reflect.TypeFor[T]()).Elem()
	for _, f := range s.fields {
		if f.Default != "" {
			_ = setString(v.FieldByIndex(f.index), f.Default) // checked by buildSchema
		}
	}
	var b strings.Builder
	if err := writeExample(&b, s.nodes, v, 0); err != nil {
		return nil, err
	}
	return []byte(b.String()), nil
}

func writeExample(b *strings.Builder, nodes []*node, root reflect.Value, depth int) error {
	indent := strings.Repeat("  ", depth)
	for i, n := range nodes {
		if i > 0 && depth == 0 {
			b.WriteString("\n")
		}
		if n.desc != "" {
			for line := range strings.SplitSeq(n.desc, "\n") {
				b.WriteString(strings.TrimRight(indent+"# "+line, " ") + "\n")
			}
		}
		key, err := flowYAML(n.name)
		if err != nil {
			return err
		}
		switch {
		case n.field == nil && len(n.children) == 0:
			b.WriteString(indent + key + ": {}\n")
		case n.field == nil:
			b.WriteString(indent + key + ":\n")
			if err := writeExample(b, n.children, root, depth+1); err != nil {
				return err
			}
		case n.field.Secret:
			b.WriteString(indent + "# " + key + ": file:/path/to/" + n.name + "\n")
		default:
			val := root.FieldByIndex(n.field.index).Interface()
			if d, ok := val.(time.Duration); ok {
				val = Duration(d)
			}
			text, err := flowYAML(val)
			if err != nil {
				return fmt.Errorf("config: example value of %s: %w", n.field.Key, err)
			}
			b.WriteString(indent + key + ": " + text + "\n")
		}
	}
	return nil
}

// flowYAML renders v as YAML on one line: lists and maps in flow style,
// strings with line breaks double-quoted.
func flowYAML(v any) (string, error) {
	var n yaml.Node
	if err := n.Encode(v); err != nil {
		return "", fmt.Errorf("encode: %w", err)
	}
	flow(&n)
	out, err := yaml.Marshal(&n)
	if err != nil {
		return "", fmt.Errorf("encode: %w", err)
	}
	return strings.TrimSuffix(string(out), "\n"), nil
}

func flow(n *yaml.Node) {
	switch n.Kind {
	case yaml.SequenceNode, yaml.MappingNode:
		n.Style = yaml.FlowStyle
	case yaml.ScalarNode:
		if strings.ContainsAny(n.Value, "\n\r") {
			n.Style = yaml.DoubleQuotedStyle
		}
	case yaml.DocumentNode, yaml.AliasNode:
	}
	for _, c := range n.Content {
		flow(c)
	}
}

// EnvDocs returns a Markdown table of the environment variables of T under
// prefix: variable (and its _FILE form for secrets), key, type, default and
// description. Keys without a variable are left out. It returns an error
// wrapping [ErrSchema] when T cannot be used, and an error when prefix is
// empty.
func EnvDocs[T any](prefix string) (string, error) {
	if prefix == "" {
		return "", errNoPrefix
	}
	s, err := buildSchema(reflect.TypeFor[T](), prefix)
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("| Variable | Key | Type | Default | Description |\n")
	b.WriteString("| -------- | --- | ---- | ------- | ----------- |\n")
	for _, f := range s.fields {
		if f.Env == "" {
			continue
		}
		vars := code(f.Env)
		if f.Secret {
			vars += ", " + code(f.Env+"_FILE")
		}
		def := ""
		if f.Default != "" {
			def = code(f.Default)
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s |\n", vars, code(f.Key), f.Type, def, cell(f.Description))
	}
	return b.String(), nil
}

// code formats s as inline Markdown code.
func code(s string) string {
	if strings.Contains(s, "`") {
		return "`` " + cell(s) + " ``"
	}
	return "`" + cell(s) + "`"
}

// cell makes s safe inside a Markdown table cell.
func cell(s string) string {
	return strings.NewReplacer("|", "\\|", "\r\n", " ", "\n", " ").Replace(s)
}
