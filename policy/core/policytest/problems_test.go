package policytest_test

import (
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/aurimasniekis/go-x/policy/core"
	"github.com/aurimasniekis/go-x/policy/core/policytest"
)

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
