package exprvm

import "testing"

func TestBuiltinsAreTheAllowedOnes(t *testing.T) {
	t.Parallel()
	listed := map[string]bool{}
	for _, b := range Builtins() {
		if !IsBuiltin(b.Name) || listed[b.Name] {
			t.Errorf("%s", b.Name)
		}
		listed[b.Name] = true
	}
	for _, name := range []string{
		"all", "any", "none", "one", "count", "min", "max", "len", "lower", "upper", "trim", "abs", "int",
		"float", "string", "duration", "date", "hasPrefix", "hasSuffix",
	} {
		if !listed[name] {
			t.Errorf("%s is not listed", name)
		}
	}
}
