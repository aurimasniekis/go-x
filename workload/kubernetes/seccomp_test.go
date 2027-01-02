package kubernetes_test

import (
	"bytes"
	"errors"
	"io"
	"testing"

	"github.com/aurimasniekis/go-x/workload/kubernetes"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/fakecluster"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/gate"
)

// The profile of the option is that of the workload's Pod, and of no other one.
func TestSeccompProfileOfThePod(t *testing.T) {
	t.Parallel()
	e := newEnv(t, kubernetes.WithSeccompProfile("profiles/gox.json"))
	e.running(t, launch("a"))
	spec := fakecluster.Map(e.c.Get(e.pod(t)), "spec")
	if typ, file := fakecluster.Text(spec, "securityContext", "seccompProfile", "type"),
		fakecluster.Text(spec, "securityContext", "seccompProfile", "localhostProfile"); typ != "Localhost" || file != "profiles/gox.json" {
		t.Errorf("seccomp %s %s", typ, file)
	}
}

func TestSeccompProfilePath(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"", "/etc/x.json", "../x.json", "..", "a//b", "a/../../b", "./a"} {
		e := newEnv(t)
		if _, err := hostControl(t, e, kubernetes.WithSeccompProfile(path)); !errors.Is(err, kubernetes.ErrInvalidOption) {
			t.Errorf("%q: %v", path, err)
		}
	}
}

// The program writes the same profile as the function returns.
func TestSeccompRole(t *testing.T) {
	t.Parallel()
	for _, arch := range []string{"amd64", "arm64"} {
		want, err := kubernetes.SeccompProfile(arch)
		if err != nil {
			t.Fatal(err)
		}
		var out bytes.Buffer
		if code := gate.Main(t.Context(), []string{"seccomp", "--arch", arch}, nil, &out, io.Discard); code != 0 || !bytes.Equal(out.Bytes(), want) {
			t.Errorf("%s: exit %d, %d bytes", arch, code, out.Len())
		}
	}
	if _, err := kubernetes.SeccompProfile("386"); !errors.Is(err, kubernetes.ErrInvalidOption) {
		t.Errorf("386: %v", err)
	}
}
