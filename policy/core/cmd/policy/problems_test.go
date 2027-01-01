package main

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateProblems(t *testing.T) {
	t.Parallel()
	const head = "apiVersion: policy/set/v1\n"
	const layers = "layers: [{name: main, mode: grant, policies: [p.yaml]}]\n"
	const p = "apiVersion: policy/v1\nid: p\n"
	for _, tt := range []struct {
		name  string
		files []string
		want  []string
	}{
		{
			"compile",
			[]string{"set.yaml", head + "dynamic: true\n" + layers, "p.yaml", p + "rules:\n- id: r\n  when: |\n    true and\n    nope()\n  result: {effect: allow}\n- id: s\n  result: {}\n"},
			[]string{"p.yaml:7:5: /rules/0/when: function nope is not available", "p.yaml:10:11: /rules/1/result: a result needs an effect or a type"},
		},
		{
			"parse, in two layers",
			[]string{"set.yaml", head + "dynamic: true\nlayers: [{name: a, mode: grant, policies: [p.yaml]}, {name: b, mode: grant, policies: [q.json]}]\n", "p.yaml", p + "x: 1\n", "q.json", "{\"apiVersion\": \"policy/v1\"}"},
			[]string{"p.yaml:3:1: /x: unknown member \"x\"", "q.json:1:1: \"id\" is required"},
		},
		{
			"set file",
			[]string{"set.yaml", head + "dynamic: 7\nnope: 1\n" + layers},
			[]string{"set.yaml:2:10: /dynamic: this is a number, not a boolean", "set.yaml:3:1: /nope: unknown member \"nope\""},
		},
		{
			"layer",
			[]string{"set.yaml", head + "dynamic: true\nlayers: [{name: main, mode: both, policies: [p.yaml]}]\n", "p.yaml", p},
			[]string{"set.yaml:3:29: /layers/0/mode: mode must be guard or grant"},
		},
		{
			"schema",
			[]string{"set.yaml", head + "schema: s.yaml\n" + layers, "s.yaml", "type: object\nfields:\n  a: {type: no}\n"},
			[]string{"s.yaml:3:13: /fields/a/type: this must be one of any, object, list, string, int, float, bool, time"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			set := write(t, tt.files...)
			code, stdout, stderr := invoke(t, "", "validate", set)
			var want strings.Builder
			for _, line := range tt.want {
				want.WriteString(filepath.Dir(set) + string(filepath.Separator) + line + "\n")
			}
			if code != exitInvalid || stdout != "" || stderr != want.String() {
				t.Errorf("%d %q\ngot  %s\nwant %s", code, stdout, stderr, want.String())
			}
			// Other commands say what they said before.
			if code, _, stderr := invoke(t, "", "evaluate", set, "in.json"); code != exitInvalid || !strings.HasPrefix(stderr, "policy evaluate: ") {
				t.Errorf("%d %q", code, stderr)
			}
		})
	}
}
