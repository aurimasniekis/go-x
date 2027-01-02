package kubernetes_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"io"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/kubernetes"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/fakecluster"
)

// blob is an injected file of n bytes.
func blob(path string, n int) isolation.Injection {
	content := bytes.Repeat([]byte("x"), n)
	return isolation.Injection{Path: path, Mode: 0o444, Open: func(context.Context, isolation.Target) (isolation.Blob, error) {
		return isolation.Blob{Size: int64(len(content)), SHA256: sha256.Sum256(content), Body: io.NopCloser(bytes.NewReader(content))}, nil
	}}
}

// Files that are within the limit on injections work, whatever their size,
// and everything of the workload can be removed again.
func TestLargeInjections(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	l := launch("big")
	l.Inject = []isolation.Injection{blob("/opt/big", 12<<20)}
	in, err := e.platform.Prepare(t.Context(), l)
	if err != nil {
		t.Fatalf("Prepare: %v", err)
	}
	if err := in.Close(t.Context()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if left := e.leftovers(); len(left) > 0 {
		t.Errorf("left: %v", left)
	}
}

// What lies in the namespace does not stop Sweep: other workloads with large
// files, and large objects that only claim to be the platform's.
func TestSweepAmongLargeObjects(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	for _, id := range []string{"a", "b", "c", "d"} {
		l := launch(id)
		l.Inject = []isolation.Injection{blob("/opt/big", 2<<20)}
		e.prepare(t, l)
	}
	e.c.Put("/api/v1/namespaces/work/configmaps/forged", fakecluster.Object{
		"metadata": fakecluster.Object{"name": "forged", "labels": fakecluster.Object{"go-x-workload/prefix": "gox"}},
		"data":     fakecluster.Object{"x": strings.Repeat("x", 9<<20)},
	})
	restarted := platformOn(t, e.c, e.gw, e.network)
	n, err := restarted.Sweep(t.Context(), func(id string, _ int64) bool { return id != "a" })
	if err != nil || n != 1 {
		t.Fatalf("Sweep = %d, %v", n, err)
	}
	if e.c.Get("/api/v1/namespaces/work/configmaps/forged") == nil {
		t.Error("an object of another party was removed")
	}
}

// More than the limit is refused before anything is created.
func TestInjectionLimitComesFirst(t *testing.T) {
	t.Parallel()
	e := newEnv(t, kubernetes.WithInjectionLimit(1<<20))
	l := launch("big")
	l.Inject = []isolation.Injection{blob("/opt/a", 1<<19), blob("/opt/b", 1<<19+1)}
	if _, err := e.platform.Prepare(t.Context(), l); err == nil {
		t.Fatal("Prepare passed")
	}
	if left := e.leftovers(); len(left) > 0 {
		t.Errorf("created: %v", left)
	}
}

// Programs with different prefixes that share the namespaces and the range of
// ports never get the same port, and do not disturb each other.
func TestTwoPrefixesShareThePorts(t *testing.T) {
	t.Parallel()
	e := newEnv(t)
	first := e.running(t, launch("a"))
	second := platformOn(t, e.c, e.gw, e.network, kubernetes.WithNamePrefix("other"))
	in, err := second.Prepare(t.Context(), launch("b"))
	if err != nil {
		t.Fatalf("second program: %v", err)
	}
	t.Cleanup(func() { _ = in.Close(context.Background()) })
	if err := in.Start(t.Context()); err != nil {
		t.Fatalf("second program: %v", err)
	}
	a, _ := e.gw.attachment("a/1")
	b, _ := e.gw.attachment("b/1")
	for _, f := range a.Ports {
		if slices.ContainsFunc(b.Ports, func(o kubernetes.Forward) bool { return o.Target == f.Target }) {
			t.Errorf("port %d serves both", f.Target)
		}
	}
	select {
	case <-first.Broken():
		_, err := waitFor(t, first)
		t.Fatalf("the first workload broke: %v", err)
	case <-time.After(time.Second):
	}
}
