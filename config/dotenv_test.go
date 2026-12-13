package config_test

import (
	"errors"
	"reflect"
	"testing"

	"github.com/aurimasniekis/go-x/config"
)

func TestParseDotenv(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name     string
		in       string
		want     []config.EnvVar
		wantLine int
	}{
		{name: "empty", in: ""},
		{name: "comments and blanks", in: "# c\n\n   \n\t# indented\n"},
		{name: "plain", in: "A=1\nB = two \n", want: []config.EnvVar{{"A", "1", 1}, {"B", "two", 2}}},
		{name: "export", in: "export A=1\nexport\tB=2\nexportC=3\n", want: []config.EnvVar{{"A", "1", 1}, {"B", "2", 2}, {"exportC", "3", 3}}},
		{name: "empty value", in: "A=\nB=   # nothing\n", want: []config.EnvVar{{"A", "", 1}, {"B", "", 2}}},
		{name: "inline comment", in: "A=x # note\nB=x#not-a-comment\nC=#c\n", want: []config.EnvVar{{"A", "x", 1}, {"B", "x#not-a-comment", 2}, {"C", "", 3}}},
		{name: "single quotes", in: "A='a \\n $B # x' # c\n", want: []config.EnvVar{{"A", "a \\n $B # x", 1}}},
		{name: "double quotes", in: "A=\"a\\nb\\t\\\"c\\\" \\\\ \\$ \\q\"\n", want: []config.EnvVar{{"A", "a\nb\t\"c\" \\ $ \\q", 1}}},
		{name: "multi-line", in: "KEY=\"line1\nline2\"\nB='x\ny'\nC=3\n", want: []config.EnvVar{{"KEY", "line1\nline2", 1}, {"B", "x\ny", 3}, {"C", "3", 5}}},
		{name: "escaped newline", in: "A=\"x\\\ny\"\nB=1\n", want: []config.EnvVar{{"A", "x\\\ny", 1}, {"B", "1", 3}}},
		{name: "duplicate keeps first position", in: "A=1\nB=2\nA=3\n", want: []config.EnvVar{{"A", "3", 1}, {"B", "2", 2}}},
		{name: "bom and crlf", in: "\xef\xbb\xbfA=1\r\nB=\"2\"\r\n", want: []config.EnvVar{{"A", "1", 1}, {"B", "2", 2}}},
		{name: "lone cr is a line end", in: "A=1\rB=2\r", want: []config.EnvVar{{"A", "1", 1}, {"B", "2", 2}}},
		{name: "equals in value", in: "A=b=c\n", want: []config.EnvVar{{"A", "b=c", 1}}},
		{name: "no newline at end", in: "A='x'", want: []config.EnvVar{{"A", "x", 1}}},
		{name: "no equals", in: "A=1\nJUSTNAME\n", wantLine: 2},
		{name: "bad name", in: "1A=x\n", wantLine: 1},
		{name: "space in name", in: "A B=x\n", wantLine: 1},
		{name: "unterminated", in: "A=1\nB=\"abc\nC=2\n", wantLine: 2},
		{name: "unterminated single", in: "B='abc", wantLine: 1},
		{name: "trailing text", in: "A=\"x\" y\n", wantLine: 1},
		{name: "trailing text after multi-line", in: "A=\"x\ny\" z\n", wantLine: 2},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			got, err := config.ParseDotenv([]byte(tt.in))
			if tt.wantLine != 0 {
				de, ok := errors.AsType[*config.DotenvError](err)
				if !ok || de.Line != tt.wantLine || !errors.Is(err, config.ErrSyntax) {
					t.Fatalf("ParseDotenv = %v, %v; want an error on line %d", got, err, tt.wantLine)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("ParseDotenv =\n%+v\nwant\n%+v", got, tt.want)
			}
		})
	}
}

func TestDotenvErrorHidesText(t *testing.T) {
	t.Parallel()
	_, err := config.ParseDotenv([]byte("PASSWORD=\"hunter2\" trailing\n"))
	if err == nil || err.Error() != "config: .env line 1: unexpected text after the closing quote" {
		t.Errorf("error = %v", err)
	}
}
