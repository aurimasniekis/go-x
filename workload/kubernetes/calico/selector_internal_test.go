package calico

import (
	"strings"
	"testing"
)

func TestSelector(t *testing.T) {
	t.Parallel()
	labels := map[string]string{"app": "web", "tier": "1", "projectcalico.org/namespace": "work"}
	tests := map[string]bool{
		"":                                      true,
		"all()":                                 true,
		"global()":                              false,
		"has(app)":                              true,
		"!has(app)":                             false,
		"has(none)":                             false,
		"app == 'web'":                          true,
		`app == "db"`:                           false,
		"app != 'web'":                          false,
		"none != 'x'":                           true,
		"app in {'db', 'web'}":                  true,
		"app not in {'db', 'web'}":              false,
		"none not in {'x'}":                     true,
		"none in {}":                            false,
		"app contains 'e'":                      true,
		"app starts with 'w'":                   true,
		"app ends with 'w'":                     false,
		"app == 'db' || tier == '1'":            true,
		"app == 'web' && tier == '2'":           false,
		"!(app == 'db') && has(tier)":           true,
		"projectcalico.org/namespace == 'work'": true,
	}
	for selector, want := range tests {
		got, _, err := evaluate(selector, labels)
		if err != nil || got != want {
			t.Errorf("%q = %v, %v; want %v", selector, got, err, want)
		}
	}
	// What is not understood may select.
	for _, selector := range []string{
		"app ~= 'x'", "app == web", "(has(app)", "has(app) has(app)", "nothing()", "app in {web}", "app not 'x'",
		"'app' == 'x'", "app ==", "app == 'x", "has(none) && (", "pcsa.role == 'x'",
	} {
		if !mayMatch(selector, labels) {
			t.Errorf("%q does not count", selector)
		}
	}
	deep := strings.Repeat("!(", 100)
	if _, _, err := evaluate(deep, labels); err == nil {
		t.Error("unbounded nesting")
	}
}

func FuzzSelector(f *testing.F) {
	f.Add("!(app == 'web') || has(x) && app in {'a','b'}")
	f.Add("app not in {")
	f.Fuzz(func(t *testing.T, selector string) {
		v, _, err := evaluate(selector, map[string]string{"app": "web"})
		if err != nil && !mayMatch(selector, nil) {
			t.Errorf("%q: an error must count", selector)
		}
		_ = v
	})
}

func BenchmarkSelector(b *testing.B) {
	labels := map[string]string{"app": "web"}
	for b.Loop() {
		mayMatch("!(app == 'db') && (has(tier) || app in {'a','web'})", labels)
	}
}
