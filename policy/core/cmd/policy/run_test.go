package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/iotest"
	"unicode"
)

const (
	set     = "testdata/policy.yaml"
	changed = "testdata/changed.yaml"
	tests   = "testdata/tests.yaml"
)

func invoke(t *testing.T, stdin string, args ...string) (code int, stdout, stderr string) {
	t.Helper()
	var out, errs bytes.Buffer
	code = run(t.Context(), args, strings.NewReader(stdin), &out, &errs)
	return code, out.String(), errs.String()
}

// write puts files into a new directory and returns the path of the first.
func write(t *testing.T, files ...string) string {
	t.Helper()
	dir := t.TempDir()
	for i := 0; i+1 < len(files); i += 2 {
		if err := os.WriteFile(filepath.Join(dir, files[i]), []byte(files[i+1]), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, files[0])
}

// The exit codes are the interface of the command.
func TestExitCodes(t *testing.T) {
	t.Parallel()
	head := "apiVersion: policy/set/v1\ndynamic: true\n"
	layer := "layers: [{name: main, mode: grant, policies: [p.yaml]}]\n"
	rule := func(result string) string {
		return "apiVersion: policy/v1\nid: p\nstrategy: first_applicable\nrules: [{id: r, result: " + result + "}]\n"
	}
	made := func(setBody, policyBody string) string { return write(t, "set.yaml", setBody, "p.yaml", policyBody) }
	typed := made(head+"results: {pool: {}}\n"+layer, rule("{type: pool}"))
	nothing := made(head+layer, "apiVersion: policy/v1\nid: p\n")
	asks := made(head+layer, rule("{effect: require_approval}"))
	input := write(t, "in.json", `{"who":"alice"}`)
	// Valid but for its size.
	tooBig := write(t, "set.yaml", head+layer+"#"+strings.Repeat("a", 1<<20)+"\n", "p.yaml", rule("{effect: allow}"))
	noRules := made(head+layer, "apiVersion: policy/v1\nid: p\n")
	refusal := write(t, "t.yaml", "apiVersion: policy/test/v1\ncases: [{name: a, input: {}, expect: {effect: deny}}]\n")

	for _, tt := range []struct {
		name  string
		stdin string
		args  []string
		want  int
	}{
		{"help", "", []string{"help"}, exitOK},
		{"help flag", "", []string{"test", "-h"}, exitOK},
		{"no command", "", nil, exitUsage},
		{"unknown command", "", []string{"run"}, exitUsage},
		{"unknown flag", "", []string{"validate", "-x", set}, exitUsage},
		{"flag of another command", "", []string{"validate", "-json", set}, exitUsage},
		{"bad time", "", []string{"evaluate", "-now", "today", set, input}, exitUsage},
		{"too few", "", []string{"compare", set, changed}, exitUsage},
		{"too many", "", []string{"validate", set, set}, exitUsage},
		{"bad coverage", "", []string{"test", "-min-coverage", "101", set, tests}, exitUsage},
		{"validate stdin", head, []string{"validate", "-"}, exitUsage},
		{"evaluate set from stdin", "", []string{"evaluate", "-", input}, exitUsage},
		{"explain set from stdin", "", []string{"explain", "-", input}, exitUsage},
		{"test set from stdin", "", []string{"test", "-", tests}, exitUsage},
		{"compare before from stdin", "", []string{"compare", "-", set, tests}, exitUsage},
		{"compare after from stdin", "", []string{"compare", set, "-", tests}, exitUsage},
		{"no layers", "", []string{"validate", write(t, "s.yaml", head)}, exitInvalid},
		{"empty layers", "", []string{"validate", write(t, "s.yaml", head+"layers: []\n")}, exitInvalid},
		{"no rule to cover", "", []string{"test", "-min-coverage", "1", noRules, refusal}, exitNo},
		{"no rule, no minimum", "", []string{"test", noRules, refusal}, exitOK},

		{"valid", "", []string{"validate", set}, exitOK},
		{"no set", "", []string{"validate", "testdata/none.yaml"}, exitInvalid},
		{"not a set", "", []string{"validate", tests}, exitInvalid},
		{"set version", "", []string{"validate", write(t, "s.yaml", "apiVersion: v2\nlayers: []\n")}, exitInvalid},
		{"set yaml", "", []string{"validate", write(t, "s.yaml", "a: &x 1\n")}, exitInvalid},
		{"no schema", "", []string{"validate", write(t, "s.yaml", "apiVersion: policy/set/v1\nlayers: []\n")}, exitInvalid},
		{"both schemas", "", []string{"validate", write(t, "s.yaml", head+"schema: x.yaml\nlayers: []\n")}, exitInvalid},
		{"schema missing", "", []string{"validate", write(t, "s.yaml", "apiVersion: policy/set/v1\nschema: x.yaml\nlayers: []\n")}, exitInvalid},
		{"schema outside", "", []string{"validate", write(t, "s.yaml", "apiVersion: policy/set/v1\nschema: ../x.yaml\nlayers: []\n")}, exitInvalid},
		{"schema unreadable", "", []string{"validate", write(t, "s.yaml", "apiVersion: policy/set/v1\nschema: .\nlayers: []\n")}, exitInvalid},
		{"schema yaml", "", []string{"validate", write(t, "s.yaml", "apiVersion: policy/set/v1\nschema: x.yaml\nlayers: []\n", "x.yaml", "a: &x 1\n")}, exitInvalid},
		{"schema type", "", []string{"validate", write(t, "s.yaml", "apiVersion: policy/set/v1\nschema: x.json\nlayers: []\n", "x.json", `{"type":"map"}`)}, exitInvalid},
		{"merge", "", []string{"validate", made(head+"obligations: {log: {merge: all}}\n"+layer, rule("{effect: allow}"))}, exitInvalid},
		{"limit", "", []string{"validate", made(head+"limits: {max_steps: -1}\n"+layer, rule("{effect: allow}"))}, exitInvalid},
		{"function", "", []string{"validate", made(head+"functions: [exec]\n"+layer, rule("{effect: allow}"))}, exitInvalid},
		{"no policy file", "", []string{"validate", made(head+"layers: [{name: main, mode: grant, policies: [none.yaml]}]\n", "")}, exitInvalid},
		{"does not compile", "", []string{"validate", made(head+layer, rule("{type: pool}"))}, exitInvalid},
		{"big file", "", []string{"validate", tooBig}, exitInvalid},

		{"allowed", "", []string{"evaluate", set, input}, exitOK},
		{"allowed from stdin", "who: alice", []string{"evaluate", set, "-"}, exitOK},
		{"denied", "who: eve", []string{"evaluate", set, "-"}, exitNo},
		{"obligation not handled", "who: bob", []string{"evaluate", set, "-"}, exitNo},
		{"obligation handled", "who: bob", []string{"evaluate", "-handle", "log", set, "-"}, exitOK},
		{"approval", "{}", []string{"evaluate", asks, "-"}, exitNo},
		{"typed result", "{}", []string{"evaluate", typed, "-"}, exitOK},
		{"no result", "{}", []string{"evaluate", nothing, "-"}, exitNo},
		{"indeterminate", "{}", []string{"evaluate", set, "-"}, exitEvaluation},
		{"invalid input", "x: 1", []string{"evaluate", set, "-"}, exitEvaluation},
		{"input not an object", "[1]", []string{"evaluate", set, "-"}, exitInvalid},
		{"input yaml", "a: &x 1", []string{"evaluate", set, "-"}, exitInvalid},
		{"no input", "", []string{"evaluate", set, "testdata/none.json"}, exitInvalid},
		{"input is a directory", "", []string{"evaluate", set, "testdata"}, exitInvalid},
		{"evaluate bad set", "", []string{"evaluate", "none", input}, exitInvalid},

		{"explain allowed", "", []string{"explain", set, input}, exitOK},
		{"explain denied", "who: eve", []string{"explain", "-json", set, "-"}, exitNo},
		{"explain indeterminate", "{}", []string{"explain", set, "-"}, exitEvaluation},
		{"explain bad set", "", []string{"explain", "none", input}, exitInvalid},

		{"tests pass", "", []string{"test", set, tests}, exitOK},
		{"tests pass in JSON", "", []string{"test", "-json", "-min-coverage", "100", set, tests}, exitOK},
		{"test fails", "", []string{"test", set, "testdata/failing.yaml"}, exitNo},
		{"coverage too low", "", []string{"test", "-min-coverage", "50", set, "testdata/partial.json"}, exitNo},
		{"test bad set", "", []string{"test", "none", tests}, exitInvalid},
		{"no tests", "", []string{"test", set, "none.yaml"}, exitInvalid},
		{"not tests", "", []string{"test", set, set}, exitInvalid},
		{"same case twice", "", []string{"test", set, tests, tests}, exitInvalid},

		{"no difference", "", []string{"compare", set, set, tests}, exitOK},
		{"difference", "", []string{"compare", set, changed, tests}, exitNo},
		{"difference in JSON", "", []string{"compare", "-json", set, changed, tests}, exitNo},
		{"compare bad before", "", []string{"compare", "none", set, tests}, exitInvalid},
		{"compare bad after", "", []string{"compare", set, "none", tests}, exitInvalid},
		{"compare no tests", "", []string{"compare", set, set, "none"}, exitInvalid},
		{"compare same case twice", "", []string{"compare", set, set, tests, tests}, exitInvalid},
	} {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if code, out, errs := invoke(t, tt.stdin, tt.args...); code != tt.want {
				t.Errorf("policy %q = %d, want %d\n%s%s", tt.args, code, tt.want, out, errs)
			}
		})
	}
}

func TestOutput(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		args []string
		has  []string
	}{
		{[]string{"help"}, []string{"usage: policy", "Exit codes:"}},
		{[]string{"validate", set}, []string{"valid: sha256:"}},
		{[]string{"evaluate", "-now", "2027-01-01T00:00:00Z", set, "-"}, []string{`"effect": "allow"`}},
		{[]string{"explain", set, "-"}, []string{"policy access: allow", "who = alice"}},
		{[]string{"test", set, "testdata/partial.json"}, []string{"not covered: project/access/bob", "not covered: project/access/(default)", "1 cases, 0 failed, 33% of rules covered"}},
		{[]string{"test", set, "testdata/failing.yaml"}, []string{"FAIL eve may: outcome: got deny, want allow"}},
		{[]string{"compare", set, changed, tests}, []string{"newly denied: alice may (allow -> deny)", "3 cases, 1 differ"}},
		{[]string{"compare", changed, set, tests}, []string{"newly allowed: alice may (deny -> allow)"}},
	} {
		code, out, errs := invoke(t, "who: alice", tt.args...)
		for _, want := range tt.has {
			if !strings.Contains(out, want) {
				t.Errorf("policy %q (%d) printed %q and %q, without %q", tt.args, code, out, errs, want)
			}
		}
	}
	_, out, _ := invoke(t, "", "compare", set, write(t,
		"s.yaml", "apiVersion: policy/set/v1\ndynamic: true\nobligations: {log: {merge: repeat}}\nlayers: [{name: project, mode: grant, policies: [p.yaml]}]\n",
		"p.yaml", "apiVersion: policy/v1\nid: access\nrules: [{id: all, result: {effect: allow}}]\n"), tests)
	for _, want := range []string{"obligations changed: bob must log", "- log map[]", "newly allowed: others may not"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in %q", want, out)
		}
	}
}

// Text from a file or an input cannot break a line, move the cursor or hide
// what the command reports.
func TestEscapes(t *testing.T) {
	t.Parallel()
	// The text, as the inside of a JSON string.
	const quoted = `\r\u001b[2K\u001b[8m\n::error::\u009b\u202e\u200b\u007f`
	var hostile string
	if err := json.Unmarshal([]byte(`"`+quoted+`"`), &hostile); err != nil {
		t.Fatal(err)
	}
	q := `"` + quoted + `"`
	head := "apiVersion: policy/set/v1\ndynamic: true\nobligations: {log: {merge: repeat, parameters: {type: object, open: true}}}\n" +
		"layers: [{name: main, mode: grant, policies: [p.json]}]\n"
	policies := func(obligations string) string {
		return `{"apiVersion":"policy/v1","id":"p","rules":[{"id":"r","when":"who != ''","result":{"effect":"allow"` + obligations + `}}]}`
	}
	before := write(t, "set.yaml", head, "p.json", policies(""))
	after := write(t, "set.yaml", head, "p.json", policies(`,"obligations":[{"type":"log","parameters":{"x":`+q+`}}]`))
	cases := write(t, "t.json", `{"apiVersion":"policy/test/v1","cases":[{"name":`+q+`,"input":{"who":`+q+`},"expect":{"effect":"deny"}}]}`)
	input := write(t, "in.json", `{"who":`+q+`}`)
	badSet := write(t, "set.yaml", head+q+": 1\n")
	badCases := write(t, "t.json", `{"apiVersion":"policy/test/v1","cases":[{"name":`+q+`},{"name":`+q+`}]}`)

	for _, args := range [][]string{
		{"compare", before, after, cases},
		{"compare", "-json", before, after, cases},
		{"test", before, cases},
		{"test", "-json", before, cases},
		{"test", before, badCases},
		{"evaluate", after, input},
		{"explain", before, input},
		{"explain", "-json", before, input},
		{"validate", badSet},
		{"validate", "none" + hostile},
		{"evaluate", "-now", hostile, before, input},
		{hostile},
	} {
		_, out, errs := invoke(t, "", args...)
		all := out + errs
		if i := strings.IndexFunc(all, func(r rune) bool { return r != '\n' && (unicode.IsControl(r) || unicode.Is(unicode.Cf, r)) }); i >= 0 {
			t.Errorf("policy %.20q printed a raw character: %q", args, all[i:])
		}
		if strings.Contains(all, "\n::error::") {
			t.Errorf("policy %.20q started a line with input text: %q", args, all)
		}
	}
	_, out, _ := invoke(t, "", "compare", before, after, cases)
	for _, want := range []string{`obligations changed: \r\x1b[2K\x1b[8m\n::error::\u009b\u202e\u200b\x7f (allow -> allow)`, `+ log map[x:\r\x1b`} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in %q", want, out)
		}
	}
}

// failingWriter refuses every write, like a closed pipe.
type failingWriter struct{}

func (failingWriter) Write([]byte) (int, error) { return 0, errors.New("closed") }

// Output that cannot be written is not reported as a result.
func TestWriteFails(t *testing.T) {
	t.Parallel()
	for _, args := range [][]string{
		{"evaluate", set, "-"},
		{"explain", "-json", set, "-"},
		{"test", "-json", set, tests},
		{"compare", "-json", set, changed, tests},
	} {
		if code := run(t.Context(), args, strings.NewReader("who: alice"), failingWriter{}, io.Discard); code == exitOK {
			t.Errorf("policy %q = %d", args, code)
		}
	}
}

func TestReadFails(t *testing.T) {
	t.Parallel()
	if code := run(t.Context(), []string{"evaluate", set, "-"}, iotest.ErrReader(errors.New("gone")), io.Discard, io.Discard); code != exitInvalid {
		t.Errorf("code %d", code)
	}
}
