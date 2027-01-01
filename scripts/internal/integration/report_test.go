package integration_test

import (
	"io"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/scripts/internal/integration"
)

// stream builds a go test -json stream from "action test" lines; "-" stands
// for the package itself.
func stream(lines ...string) string {
	var b strings.Builder
	for _, l := range lines {
		action, test, _ := strings.Cut(l, " ")
		if test == "-" {
			test = ""
		}
		b.WriteString(`{"Action":"` + action + `","Package":"m","Test":"` + test + `"}` + "\n")
	}
	return b.String()
}

func TestReport(t *testing.T) {
	t.Parallel()
	passed := stream("run TestIntegration", "pass TestIntegration", "pass -")
	tests := []struct {
		name    string
		stream  string
		require []string
		ok      bool
		want    string // must appear in the report
	}{
		{"pass", passed, []string{"TestIntegration"}, true, "verified"},
		{"skip", stream("run TestIntegration", "skip TestIntegration", "pass -"), nil, false, "| `TestIntegration` | not verified | skipped |"},
		{"skipped subtest", stream("run T", "run T/a", "skip T/a", "pass T", "pass -"), []string{"T"}, false, "| `T/a` | not verified | skipped |"},
		{"required test missing", passed, []string{"TestIntegration", "TestIntegration/docker"}, false, "| `TestIntegration/docker` | not verified | required test did not run |"},
		{"nothing ran", stream("start -", "pass -"), nil, false, "no test ran"},
		{"no test files", stream("skip -"), nil, false, "no test ran"},
		{"empty", "", nil, false, "no test ran"},
		{"fail", stream("run T", "fail T", "fail -"), nil, false, "t: failed"},
		{"unfinished test", stream("run T", "fail -"), nil, false, "| `T` | failed | did not finish |"},
		{"package fails after its tests", stream("run T", "pass T", "fail -"), nil, false, "failed outside its tests"},
		{"package cut off", stream("run T", "pass T"), nil, false, "the package did not finish"},
		{"last line unterminated", strings.TrimSuffix(passed, "\n"), nil, true, "verified"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := integration.NewCollector(io.Discard)
			// Written in pieces, as a pipe delivers it.
			for i := 0; i < len(tt.stream); i += 7 {
				_, _ = io.WriteString(c, tt.stream[i:min(i+7, len(tt.stream))])
			}
			r := c.Report(tt.require)
			if r.OK() != tt.ok {
				t.Errorf("OK = %v, want %v: %+v", r.OK(), tt.ok, r)
			}
			if md := r.Markdown("t"); !strings.Contains(md, tt.want) {
				t.Errorf("report lacks %q:\n%s", tt.want, md)
			}
		})
	}
}

func TestCollectorOutput(t *testing.T) {
	t.Parallel()
	var out strings.Builder
	c := integration.NewCollector(&out)
	_, _ = io.WriteString(c, `{"Action":"output","Package":"m","Output":"hello\n"}`+"\nnot json\n")
	if got, want := out.String(), "hello\nnot json\n"; got != want {
		t.Errorf("output = %q, want %q", got, want)
	}
}
