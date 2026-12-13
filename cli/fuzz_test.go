package cli_test

import (
	"bytes"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/buildinfo"
	"github.com/aurimasniekis/go-x/cli"
)

// FuzzDispatch checks that arbitrary arguments never panic and always map
// to a known exit code.
func FuzzDispatch(f *testing.F) {
	for _, s := range []string{"version", "version -json", "bogus", "help", "-h", "", "version -x -y"} {
		f.Add(s)
	}
	run := cli.Dispatch(cli.VersionCommand(buildinfo.Info{Name: "app", Version: "1"}))
	f.Fuzz(func(t *testing.T, s string) {
		var out, errb bytes.Buffer
		code := cli.Execute(t.Context(), run, strings.Fields(s), &out, &errb)
		if code != 0 && code != 1 && code != 2 {
			t.Fatalf("unexpected code %d for %q", code, s)
		}
	})
}
