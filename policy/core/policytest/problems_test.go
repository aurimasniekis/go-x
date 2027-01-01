package policytest_test

import (
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/policy/core"
	"github.com/aurimasniekis/go-x/policy/core/policytest"
)

// A file with many faults lists only the first MaxProblems.
func TestSuiteProblemsAreLimited(t *testing.T) {
	t.Parallel()
	members := strings.Repeat("{\"nope\":1},", 2*policy.MaxProblems)
	_, err := policytest.ParseJSON([]byte(`{"apiVersion":"policy/test/v1","cases":[` + members + `{"name":"a"}]}`))
	if got := policy.Problems(err); len(got) != policy.MaxProblems {
		t.Errorf("%d problems", len(got))
	}
}

// An empty error expects no failure, and the document schema accepts it.
func TestEmptyExpectedError(t *testing.T) {
	t.Parallel()
	doc := []byte(`{"apiVersion":"policy/test/v1","cases":[{"name":"a","expect":{"effect":"deny","error":""}}]}`)
	if _, err := policytest.ParseJSON(doc); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(policytest.DocumentSchema()), `"enum":["indeterminate","invalid_input",""]`) {
		t.Error("the document schema refuses an empty error")
	}
}

func TestSuiteProblems(t *testing.T) {
	t.Parallel()
	for _, tt := range []struct {
		name  string
		parse func([]byte) (policytest.Suite, error)
		data  string
		want  []string
	}{
		{
			"YAML members", policytest.ParseYAML,
			"apiVersion: policy/test/v1\ncases:\n- name: é\n  nope: 1\n  expect: {effect: perhaps}\n",
			[]string{"4:3 /cases/0/nope", "5:20 /cases/0/expect/effect"},
		},
		{
			"JSON members", policytest.ParseJSON,
			"{\"apiVersion\": \"policy/test/v1\",\n \"cases\": [{\"name\": 1, \"input\": null, \"now\": 2}]}",
			[]string{"2:21 /cases/0/name", "2:46 /cases/0/now"},
		},
		{
			"YAML cases", policytest.ParseYAML,
			"apiVersion: policy/test/v1\ncases:\n- {name: a, expect: {}}\n- name: a\n",
			[]string{"3:21 /cases/0/expect", "4:9 /cases/1/name"},
		},
		{"no cases", policytest.ParseYAML, "apiVersion: policy/test/v1\ncases: []\n", []string{"2:8 /cases"}},
		{"bad time", policytest.ParseJSON, "{\"apiVersion\":\"policy/test/v1\",\n\"cases\":[{\"name\":\"a\",\"now\":\"today\"}]}", []string{"2:28 /cases/0/now"}},
	} {
		_, err := tt.parse([]byte(tt.data))
		var got []string
		for _, p := range policy.Problems(err) {
			got = append(got, strconv.Itoa(p.Line)+":"+strconv.Itoa(p.Column)+" "+p.Path)
		}
		if !errors.Is(err, policytest.ErrInvalidSuite) || !slices.Equal(got, tt.want) {
			t.Errorf("%s: %q %v", tt.name, got, err)
		}
	}
}
