package jev

import "testing"

func FuzzParseIssues(f *testing.F) {
	for _, s := range []string{
		`{"detail":"bad"}`,
		`{"detail":[{"loc":["body",1],"msg":"m","type":"t"}]}`,
		`{"detail":{"message":"x","type":"max_tokens_exceeded"}}`,
		`{"detail":null}`, `[]`, ``, `{"detail":[1,2]}`,
	} {
		f.Add([]byte(s))
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		for _, i := range parseIssues(data) {
			_ = i.Loc + i.Message + i.Type
		}
	})
}

func TestParseIssues(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, in string
		want     int
	}{
		{"string", `{"detail":"bad"}`, 1},
		{"items", `{"detail":[{"loc":["body","q",0],"msg":"m","type":"t"},{"msg":"n"}]}`, 2},
		{"object", `{"detail":{"message":"x","type":"y"}}`, 1},
		{"object without message", `{"detail":{"other":1}}`, 1},
		{"no detail", `{}`, 0},
		{"not json", `<html>`, 0},
		{"number detail", `{"detail":5}`, 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := parseIssues([]byte(tc.in)); len(got) != tc.want {
				t.Errorf("parseIssues(%s) = %+v, want %d issues", tc.in, got, tc.want)
			}
		})
	}
}
