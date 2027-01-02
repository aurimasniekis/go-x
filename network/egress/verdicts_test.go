package egress_test

import (
	"crypto/sha256"
	"errors"
	"flag"
	"fmt"
	"os"
	"strings"
	"testing"

	"github.com/aurimasniekis/go-x/network/egress"
)

var updateVerdicts = flag.Bool("update-verdicts", false, "rewrite testdata/verdicts.golden")

// errorKind is the sentinel of an error.
func errorKind(err error) string {
	for name, sentinel := range map[string]error{
		"unavailable": egress.ErrPolicyUnavailable, "indeterminate": egress.ErrIndeterminate,
		"unsupported": egress.ErrUnsupported, "approvals": egress.ErrApprovals,
	} {
		if errors.Is(err, sentinel) {
			return name
		}
	}
	if err != nil {
		return "other"
	}
	return ""
}

// The verdicts of Decide and Resolve are those recorded before explanations
// were extended: testdata/verdicts.golden holds one digest for each of the
// random rule sets, over every operation and TLS mode. A change of what is
// allowed shows here; rewrite the file with -update-verdicts only if it is
// meant.
func TestVerdictsDoNotChange(t *testing.T) {
	t.Parallel()
	var out strings.Builder
	kinds := map[string]int{}
	randomSets(t, 1, 400, func(i int, rules, stop *egress.Rules) {
		all := sha256.New()
		record := func(verdict any, code string, err error) {
			kinds[code+errorKind(err)]++
			_, _ = fmt.Fprintf(all, "%+v %s\n", verdict, errorKind(err))
		}
		for _, mode := range randomModes {
			d, err := egress.New(serve(rules), serve(stop), egress.WithTLSMode(mode))
			if err != nil {
				t.Fatal(err)
			}
			for _, op := range randomOps() {
				for _, first := range []bool{true, false} {
					v, err := d.Decide(t.Context(), op, first)
					// The revision is a digest of policy/core's making.
					v.Revision = ""
					code := v.Code
					if v.Passthrough {
						code = "tunnel"
					} else if v.Allow {
						code = "allow"
					}
					record(v, code, err)
				}
			}
			for _, name := range []string{host, otherHost} {
				r, err := d.Resolve(t.Context(), identity(), name)
				record(r, fmt.Sprint("resolve ", r.Allow, " "), err)
			}
		}
		_, _ = fmt.Fprintf(&out, "%03d %x\n", i, all.Sum(nil)[:12])
	})
	// The draws reach the answers that matter.
	for _, kind := range []string{
		"allow", "tunnel", egress.CodeDenied, egress.CodeTunnel, egress.CodeTLSMode, egress.CodeApprovalUnavailable,
		egress.CodeWebSocket, "indeterminate", "resolve true ", "resolve false ",
	} {
		if kinds[kind] < 20 {
			t.Errorf("only %d of %q in %v", kinds[kind], kind, kinds)
		}
	}
	const golden = "testdata/verdicts.golden"
	if *updateVerdicts {
		if err := os.MkdirAll("testdata", 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(golden, []byte(out.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	got, recorded := strings.Split(out.String(), "\n"), strings.Split(string(want), "\n")
	if len(got) != len(recorded) {
		t.Fatalf("%d lines, %d recorded", len(got), len(recorded))
	}
	for i := range got {
		if got[i] != recorded[i] {
			t.Errorf("verdicts changed for set %q, recorded %q", got[i], recorded[i])
		}
	}
}
