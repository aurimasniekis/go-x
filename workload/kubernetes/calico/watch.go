package calico

import (
	"context"
	"net/url"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/workload/kubernetes"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/kube"
)

type watch struct {
	path  string
	query url.Values
}

// watched are the collections whose changes can change what Verify, Widening,
// Exposed or Capabilities say.
func (n *Network) watched(ctx context.Context, r kubernetes.Rules) []watch {
	namespaces := []string{r.Namespace}
	for _, p := range r.Egress {
		namespaces = append(namespaces, p.Namespace)
	}
	var out []watch
	var optional []string
	for _, ns := range namespaces {
		out = append(out, watch{path: policies(ns)})
		for _, group := range groups() {
			optional = append(optional, group+"/namespaces/"+ns+"/networkpolicies")
		}
	}
	for _, group := range groups() {
		for _, path := range []string{"/globalnetworkpolicies", "/felixconfigurations", tiersPath, globalSetsPath, setsPath, endpointsPath} {
			optional = append(optional, group+path)
		}
	}
	// What is not served cannot be watched.
	for _, path := range append(optional, adminPaths()...) {
		if !kube.IsNotFound(n.api.Get(ctx, path, nil)) {
			out = append(out, watch{path: path})
		}
	}
	return append(out, watch{
		path:  "/apis/apps/v1/namespaces/" + n.daemonNamespace + "/daemonsets",
		query: url.Values{"fieldSelector": {"metadata.name=" + n.daemonName}},
	})
}

// Watch calls changed whenever a policy or a setting of Felix may have
// changed, until ctx ends or one of the watches cannot go on.
func (n *Network) Watch(ctx context.Context, r kubernetes.Rules, changed func()) error {
	list := n.watched(ctx, r)
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	retry := func(ctx context.Context) bool {
		select {
		case <-time.After(time.Second):
			return true
		case <-ctx.Done():
			return false
		}
	}
	var tasks sync.WaitGroup
	var once sync.Once
	var first error
	for _, w := range list {
		tasks.Go(func() {
			err := n.api.Watch(ctx, w.path, w.query, changed, retry)
			once.Do(func() { first = err })
			cancel()
		})
	}
	tasks.Wait()
	return first
}
