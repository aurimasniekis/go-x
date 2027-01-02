package kubernetes_test

import (
	"bytes"
	"testing"

	"github.com/aurimasniekis/go-x/workload/isolation"
)

func TestLifecycle(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	in := e.running(t, launch("a"))
	for _, f := range in.Report().Findings {
		t.Logf("%s %s %v %s", f.Guarantee, f.Level, f.Evidence, f.Detail)
	}
	if err := in.Report().Check(profile()); err != nil {
		t.Errorf("report: %v", err)
	}
	var logs bytes.Buffer
	if err := in.Logs(t.Context(), &logs, &logs); err != nil || logs.Len() == 0 {
		t.Errorf("Logs = %q, %v", logs.String(), err)
	}
	e.c.Exit(e.pod(t), 7)
	if code, err := waitFor(t, in); code != 7 || err != nil {
		t.Errorf("Wait = %d, %v", code, err)
	}
	if err := in.Close(t.Context()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if left := e.leftovers(); len(left) != 0 {
		t.Errorf("left: %v", left)
	}
	if _, err := e.platform.Validate(t.Context(), profile()); err != nil {
		t.Errorf("Validate: %v", err)
	}
	if left := e.leftovers(); len(left) != 0 {
		t.Errorf("left after Validate: %v", left)
	}
	_ = isolation.NoVsock
}
