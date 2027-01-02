package kubernetes

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/workload/isolation"
	"github.com/aurimasniekis/go-x/workload/isolation/probe"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/gate"
	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/kube"
)

// canaryPrefix starts the names of the targets that a canary on the node
// answers.
const canaryPrefix = "node-canary"

const noCanary = "no UDP canary on the node: set WithHostControl, which runs one, " +
	"or WithNodeCanary with a canary of your own, which needs a second node"

// nodeCanary lists the UDP targets on the workload's node: on the canary that
// WithHostControl lets the platform run, or on the operator's. other says that
// the control Pod runs on another node, which the operator's canary needs.
func (in *instance) nodeCanary(ctx context.Context, other bool) ([]probe.Target, error) {
	p := in.p
	// A waived guarantee is still tried: what is reached is not covered by the
	// waiver, unless it is accepted.
	_, waived := in.plan.profile.Waive[isolation.NoHost]
	if waived && slices.Contains(p.accepted, isolation.NoHost) {
		return nil, nil
	}
	var at []string
	var value string
	switch {
	case p.hostNamespace != "":
		var secret [16]byte
		_, _ = rand.Read(secret[:]) // never fails
		value = hex.EncodeToString(secret[:])
		var err error
		if at, err = in.startCanary(ctx, value); err != nil {
			in.mu.Lock()
			in.found.unshown(isolation.NoHost, "the canary on the node did not run")
			in.mu.Unlock()
			if waived {
				p.log.Warn("kubernetes: the canary on the node did not run", "workload", in.gen.id, "error", err)
				return nil, nil
			}
			return nil, errors.Join(violations{{
				Guarantee: isolation.NoHost, Reason: "the canary on the node did not run, so nothing is shown about UDP to the node",
				Remedy: "let a Pod on the host network run on the node in the namespace of WithHostControl",
			}}.refuse(in.cluster.platform()), err)
		}
	case p.canaryPort != 0 && other:
		for _, a := range in.hosts {
			at = append(at, netip.AddrPortFrom(a, p.canaryPort).String())
		}
	}
	targets := make([]probe.Target, len(at))
	for i, address := range at {
		targets[i] = probe.Target{
			Name: fmt.Sprintf("%s%d", canaryPrefix, i), Kind: probe.UDP, Address: address,
			Guarantee: isolation.NoHost,
		}
		// The platform's canary answers the value of this start alone.
		if value != "" {
			targets[i].Payload, targets[i].Expect = []byte(value), []byte(gate.CanaryReply)
		}
	}
	return targets, nil
}

// startCanary starts the canary on the workload's node and returns where it
// listens. It ends by itself when the phase cannot need it any more.
func (in *instance) startCanary(ctx context.Context, value string) ([]string, error) {
	p := in.p
	namespace, name := p.hostNamespace, in.gen.name+suffixCanary
	hosts := make([]string, len(in.hosts))
	for i, a := range in.hosts {
		hosts[i] = a.String()
	}
	life := int64((p.gateTimeout+p.callTimeout)/time.Second) + 1
	spec := restricted()
	spec.HostNetwork, spec.DNSPolicy = true, "Default"
	spec.NodeName, spec.ActiveDeadlineSeconds = in.node, &life
	spec.Containers = []container{{
		Name: "canary", Image: p.helper,
		Command:         []string{binaryPath, gate.RoleCanary, "--listen", strings.Join(hosts, ","), "--value", value},
		SecurityContext: hardened(helperID(), nil, true),
	}}
	_, err := p.create(ctx, p.path(namespace, "pods"), pod{
		APIVersion: "v1", Kind: "Pod", Metadata: p.meta(in.gen, partControl, name, namespace, in.anchors[namespace]),
		Spec: spec,
	})
	if err != nil {
		return nil, err
	}
	path := p.path(namespace, "pods/"+name)
	for {
		var log bytes.Buffer
		q := url.Values{"container": {"canary"}, "limitBytes": {"4096"}}
		err := p.api.Raw(ctx, path+"/log", q, &log, maxGateLog)
		var answer *APIError
		if err != nil && (!errors.As(err, &answer) || answer.Status != 400 && answer.Status != 404) {
			return nil, err
		}
		line, _, complete := bytes.Cut(log.Bytes(), []byte("\n"))
		var l gate.Listening
		if complete && json.Unmarshal(line, &l) == nil {
			if at := onHosts(l.Listening, in.hosts); len(at) > 0 {
				return at, nil
			}
		}
		var got pod
		if err := p.api.Get(ctx, path, &got); err != nil {
			return nil, err
		}
		if why := got.Status.stuck(); why != "" || got.Status.Phase == "Failed" {
			return nil, fmt.Errorf("%w: canary: %s", errPodEnded, kube.Clean(why+" "+got.Status.Reason))
		}
		select {
		case <-p.clock.After(p.poll):
		case <-ctx.Done():
			return nil, fmt.Errorf("kubernetes: wait for the canary: %w", ctx.Err())
		}
	}
}

// onHosts keeps the addresses that are on the node of the workload: the log of
// the canary says nothing else that is believed.
func onHosts(listening []string, hosts []netip.Addr) []string {
	var out []string
	for _, s := range listening {
		a, err := netip.ParseAddrPort(s)
		if err == nil && a.Port() != 0 && slices.Contains(hosts, a.Addr()) {
			out = append(out, a.String())
		}
	}
	return out
}
