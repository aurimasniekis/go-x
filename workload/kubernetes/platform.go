package kubernetes

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/gate"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/kube"
)

// pollInterval is how often a Pod that is waited for is read.
const pollInterval = 500 * time.Millisecond

// Platform is an [isolation.Platform] on one Kubernetes cluster.
//
// It does not call isolation.Launch.GatewayToken: nothing of the workload's
// Pod authenticates to the gateway. The gateway tells workloads apart by the
// target port and the source address.
type Platform struct {
	api        *kube.Client
	gateway    Gateway
	namespaces Namespaces
	network    Network
	helper     string
	support    isolation.Support
	poll       time.Duration
	config

	mu     sync.Mutex
	active map[string]bool // names that this Platform prepares or holds
	next   uint32          // where the next search for free ports starts
}

var _ isolation.Platform = (*Platform)(nil)

func newClient(api API, timeout time.Duration) (*kube.Client, error) {
	client := api.Client
	if client == nil {
		client = &http.Client{}
	}
	c, err := kube.New(api.URL, client, timeout)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalidOption, err)
	}
	return c, nil
}

// cluster is what Capabilities read.
type cluster struct {
	version string
	network isolation.Capabilities
}

func (c cluster) platform() string {
	return kube.Clean("kubernetes " + c.version + " " + c.network.Platform)
}

func (p *Platform) read(ctx context.Context) (cluster, error) {
	var v struct {
		GitVersion string `json:"gitVersion"`
	}
	if err := p.api.Get(ctx, "/version", &v); err != nil {
		return cluster{}, err
	}
	n, err := p.network.Capabilities(ctx)
	if err != nil {
		return cluster{}, fmt.Errorf("kubernetes: capabilities of %s: %w", kube.Clean(p.network.Name()), err)
	}
	return cluster{version: kube.Clean(v.GitVersion), network: n}, nil
}

// supportOf is the state of the variant: the module vouches only for the
// networks it tests, and never for more than "implemented but unverified".
func (p *Platform) supportOf(c cluster) isolation.Support {
	switch s := c.network.Support; {
	case s == isolation.Incompatible || s == isolation.Unsupported:
		return s
	case s == isolation.Experimental:
		return isolation.Experimental
	default:
		return p.support
	}
}

// Capabilities reports the versions of the cluster and of the network plugin
// and the settings of the plugin. It creates nothing.
func (p *Platform) Capabilities(ctx context.Context) (isolation.Capabilities, error) {
	c, err := p.read(ctx)
	if err != nil {
		return isolation.Capabilities{}, err
	}
	return isolation.Capabilities{
		Platform: "kubernetes", Version: c.version, Support: p.supportOf(c),
		Features: maps.Clone(c.network.Features),
		Notes:    append([]string{"network: " + c.network.Platform}, c.network.Notes...),
	}, nil
}

// Validate prepares a workload that does nothing, with the same checks as
// [Platform.Prepare], and removes it. Its objects have no workload ID.
func (p *Platform) Validate(ctx context.Context, profile isolation.Profile) (isolation.Report, error) {
	in, report, err := p.prepare(ctx, isolation.Launch{
		Image: p.helper, Command: []string{binaryPath, gate.RoleHold}, DNS: true, Profile: profile,
		User: helperUser,
	}, true)
	if err != nil {
		return report, err
	}
	report = in.Report()
	if err := in.Close(ctx); err != nil {
		return report, fmt.Errorf("kubernetes: remove the validation: %w", err)
	}
	return report, nil
}

// Prepare creates everything but the workload's process and checks it: the
// Pod exists with its start gate running, which has tried the network from
// inside the Pod, and the workload's container does not exist yet.
func (p *Platform) Prepare(ctx context.Context, l isolation.Launch) (isolation.Instance, error) {
	if l.ID == "" || !utf8.ValidString(l.ID) || l.Generation < 0 {
		return nil, fmt.Errorf("%w: the ID must be non-empty UTF-8 and the generation not negative", ErrInvalidLaunch)
	}
	in, _, err := p.prepare(ctx, l, false)
	if err != nil {
		return nil, err
	}
	return in, nil
}

// refuseEarly refuses what no probe can change, before anything is created.
func (p *Platform) refuseEarly(c cluster, profile isolation.Profile) (isolation.Report, error) {
	f := findings{}
	for _, g := range isolation.Guarantees() {
		f.add(g, isolation.Enforced, isolation.ByConfig, "not checked yet")
	}
	f.features(c.network.Features)
	report := f.report(c.platform(), p.supportOf(c), p.clock.Now(), profile)
	return report, report.Check(profile)
}

// names of the generations that this Platform prepares or holds.
func (p *Platform) claim(name string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.active[name] {
		return false
	}
	p.active[name] = true
	return true
}

func (p *Platform) release(name string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	delete(p.active, name)
}

func (p *Platform) held(name string) bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.active[name]
}

// podSecurity requires the namespace to enforce the restricted standard.
func (p *Platform) namespace(ctx context.Context, name string, restricted bool) (objectMeta, error) {
	var n object
	if err := p.api.Get(ctx, "/api/v1/namespaces/"+name, &n); err != nil {
		return objectMeta{}, err
	}
	if restricted && n.Metadata.Labels["pod-security.kubernetes.io/enforce"] != "restricted" {
		return objectMeta{}, violations{{
			Guarantee: isolation.FixedNetwork,
			Reason:    "the workload namespace does not enforce the Pod Security Standard restricted",
			Remedy:    "label the namespace pod-security.kubernetes.io/enforce=restricted",
		}}.refuse("kubernetes")
	}
	return n.Metadata, nil
}

type violations []isolation.Problem

func (v violations) refuse(platform string) error {
	return &isolation.RefusedError{Platform: platform, Problems: slices.Clone(v)}
}

// caller runs code of the caller, which may block, panic or end the
// goroutine: nothing of that reaches whoever waits longer than the call
// timeout or ctx.
func (p *Platform) caller(ctx context.Context, what string, f func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, p.callTimeout)
	defer cancel()
	done := make(chan error, 1)
	go func() {
		returned := false
		defer func() {
			if r := recover(); r != nil {
				done <- errors.New("panicked")
			} else if !returned {
				done <- errors.New("ended its goroutine")
			}
		}()
		err := f(ctx)
		returned = true
		done <- err
	}()
	select {
	case err := <-done:
		if err != nil {
			return fmt.Errorf("%w: %s: %w", ErrCaller, what, err)
		}
		return nil
	case <-ctx.Done():
		return fmt.Errorf("%w: %s: %w", ErrCaller, what, ctx.Err())
	}
}

func contains(list []string, s string) bool { return slices.Contains(list, s) }

func join(list []string) string { return kube.Clean(strings.Join(list, "; ")) }
