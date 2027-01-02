package kubernetes

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aurimasniekis/go-x/workload/kubernetes/internal/kube"
)

// found is one object of a generation.
type found struct {
	path string
	part string
	meta objectMeta
	spec *serviceSpec // of a Service
}

// removal is what is known of a generation that is removed.
type removal struct {
	attachment Attachment
	told       bool // Attach was called
	grace      int  // of the workload's Pod, in seconds
	// deletePod deletes the workload's Pod and sawPod looks at it while it is
	// going, both for an instance that has to show that it stopped. stopped is
	// called once the Pods are gone, before what restricted them is removed.
	deletePod func(ctx context.Context, grace int) error
	sawPod    func(*pod) (int, bool)
	stopped   func()
}

// expected is the name that the platform gives an object of this part, which
// forged labels and annotations do not change.
func (p *Platform) expected(g generation, part string, m *objectMeta) bool {
	switch part {
	case partAnchor, partWorkload, partService:
		return m.Name == g.name
	case partControl:
		return m.Name == g.name+suffixControl || m.Name == g.name+suffixHost || m.Name == g.name+suffixCanary
	case partPeer:
		return m.Name == g.name+suffixPeer
	case partFiles:
		n, ok := strings.CutPrefix(m.Name, g.name+"-f")
		_, err := strconv.Atoi(n)
		return ok && err == nil
	case partPort:
		return m.Name == portName+m.Annotations[annotationPorts]
	}
	return false
}

// inventory lists the objects of the platform, of one generation or, with an
// empty name, of all.
func (p *Platform) inventory(ctx context.Context, name string) (map[string][]found, map[string]generation, error) {
	selector := labelPrefix + "=" + p.prefix
	if name != "" {
		selector += "," + labelInstance + "=" + name
	}
	objects := map[string][]found{}
	generations := map[string]generation{}
	add := func(namespace, resource string, m objectMeta) error {
		g, ok := p.claimed(&m)
		part := m.Labels[labelPart]
		if !ok || name != "" && g.name != name || !p.expected(g, part, &m) {
			return nil
		}
		path := p.path(namespace, resource+"/"+m.Name)
		var spec *serviceSpec
		if resource == "services" {
			var s service
			switch err := p.api.Get(ctx, path, &s); {
			case kube.IsNotFound(err):
				return nil
			case err != nil:
				return err
			}
			spec = &s.Spec
		}
		generations[g.name] = g
		objects[g.name] = append(objects[g.name], found{path: path, part: part, meta: m, spec: spec})
		return nil
	}
	var errs []error
	for _, namespace := range p.allNamespaces() {
		for _, resource := range []string{"configmaps", "pods", "services"} {
			if resource == "services" && namespace != p.gateway.Namespace {
				continue
			}
			// The metadata only: the ConfigMaps hold the injected files.
			list, err := kube.ListMetadata[object](ctx, p.api, p.path(namespace, resource), selector)
			if err != nil {
				errs = append(errs, err)
				continue
			}
			for i := range list {
				if err := add(namespace, resource, list[i].Metadata); err != nil {
					errs = append(errs, err)
				}
			}
		}
	}
	return objects, generations, errors.Join(errs...)
}

// remove removes the objects of one Prepare. g.nonce keeps it from touching
// those of another one. known is what this process told the gateway, or nil
// when it does not know, as in Sweep. The order keeps the workload closed at
// every step: the gateway lets go and the Pods go, neither waiting for the
// other, then what restricted them, and only then are the ports free again.
func (p *Platform) remove(ctx context.Context, g generation, known *removal) error {
	objects, generations, err := p.inventory(ctx, g.name)
	if err != nil {
		return fmt.Errorf("kubernetes: remove %s: %w", g.name, err)
	}
	list := slices.DeleteFunc(objects[g.name], func(f found) bool { return f.meta.Labels[labelNonce] != g.nonce })
	if known == nil {
		// The gateway may have been told of any generation that got as far as
		// its ports. What is left of it runs unwatched, so it is killed.
		known = &removal{
			attachment: p.attachmentOf(generations[g.name], list),
			told:       slices.ContainsFunc(list, func(f found) bool { return f.part == partService || f.part == partPort }),
			grace:      killGrace,
		}
	}
	detached := make(chan error, 1)
	if known.told {
		go func() {
			detached <- p.caller(ctx, "detach", func(ctx context.Context) error {
				return p.gateway.Controller.Detach(ctx, known.attachment)
			})
		}()
	} else {
		detached <- nil
	}
	// Pods go whatever becomes of the gateway.
	removed := p.removePods(ctx, list, known, partWorkload, partControl, partPeer)
	if err := errors.Join(<-detached, removed); err != nil {
		return fmt.Errorf("kubernetes: remove %s: %w", g.name, err)
	}
	if known.stopped != nil {
		known.stopped()
	}
	rules := Rules{
		Name: g.name, Namespace: p.namespaces.Workload, Labels: p.labels(g, partWorkload),
		Egress: []Peer{{Namespace: p.gateway.Namespace, Labels: maps.Clone(p.gateway.Selector)}},
	}
	if err := p.network.Remove(ctx, rules); err != nil {
		return fmt.Errorf("kubernetes: remove the policies of %s: %w", g.name, err)
	}
	// Anchors go last: they are how a later Sweep finds what is left.
	var errs []error
	for _, part := range []string{partFiles, partService, partPort, partAnchor} {
		for i := range list {
			f := &list[i]
			if f.part != part {
				continue
			}
			if err := p.api.Delete(ctx, f.path, f.meta.UID, -1); err != nil && !kube.IsConflict(err) {
				errs = append(errs, err)
			}
		}
		if err := errors.Join(errs...); err != nil {
			return fmt.Errorf("kubernetes: remove %s: %w", g.name, err)
		}
	}
	return nil
}

// removePods deletes the Pods of the parts and waits until they are gone, so
// that nothing of theirs still runs when their policies and ports go.
func (p *Platform) removePods(ctx context.Context, list []found, known *removal, parts ...string) error {
	var pods []found
	// The workload first, so that no error of another Pod leaves it running.
	for _, part := range parts {
		for i := range list {
			f := &list[i]
			if f.part != part || !strings.Contains(f.path, "/pods/") {
				continue
			}
			var err error
			switch {
			case f.part != partWorkload:
				err = p.api.Delete(ctx, f.path, f.meta.UID, 0)
			case known.deletePod != nil:
				err = known.deletePod(ctx, known.grace)
			default:
				err = p.api.Delete(ctx, f.path, f.meta.UID, known.grace)
			}
			if err != nil && !kube.IsConflict(err) {
				return err
			}
			pods = append(pods, *f)
		}
	}
	for i := range pods {
		f := &pods[i]
		for {
			var got pod
			err := p.api.Get(ctx, f.path, &got)
			if kube.IsNotFound(err) || err == nil && got.Metadata.UID != f.meta.UID {
				break
			}
			if err != nil {
				return err
			}
			if f.part == partWorkload && known.sawPod != nil {
				known.sawPod(&got)
			}
			select {
			case <-p.clock.After(p.poll):
			case <-ctx.Done():
				return fmt.Errorf("the Pod %s is still there: %w", f.meta.Name, ctx.Err())
			}
		}
	}
	return nil
}

// removeProbes removes the neighbor and the control Pods of a generation.
func (p *Platform) removeProbes(ctx context.Context, g generation) error {
	ctx, cancel := p.cleanupContext(ctx)
	defer cancel()
	objects, _, err := p.inventory(ctx, g.name)
	if err != nil {
		return fmt.Errorf("kubernetes: remove the probes: %w", err)
	}
	list := slices.DeleteFunc(objects[g.name], func(f found) bool { return f.meta.Labels[labelNonce] != g.nonce })
	if err := p.removePods(ctx, list, &removal{}, partControl, partPeer); err != nil {
		return fmt.Errorf("kubernetes: remove the probes: %w", err)
	}
	return nil
}

// attachmentOf rebuilds what the controller was told from the objects that are
// left.
func (p *Platform) attachmentOf(g generation, list []found) Attachment {
	a := Attachment{
		ID: g.id, Generation: g.generation, Namespace: p.namespaces.Workload,
		Labels: p.labels(g, partWorkload),
	}
	targets := map[uint16]bool{}
	for i := range list {
		f := &list[i]
		if f.spec == nil {
			continue
		}
		for _, port := range f.spec.Ports {
			target, err := strconv.ParseUint(fmt.Sprint(port.TargetPort), 10, 16)
			if err != nil {
				continue
			}
			a.Ports = append(a.Ports, Forward{Service: port.Port, Target: uint16(target), UDP: port.Protocol == "UDP"})
			targets[uint16(target)] = true
		}
	}
	// Reserved ports without a Service.
	for i := range list {
		f := &list[i]
		target, err := strconv.ParseUint(f.meta.Annotations[annotationPorts], 10, 16)
		if f.part == partPort && err == nil && !targets[uint16(target)] {
			a.Ports = append(a.Ports, Forward{Target: uint16(target)})
		}
	}
	return a
}

func selector(labels map[string]string) string {
	var parts []string
	for _, k := range slices.Sorted(maps.Keys(labels)) {
		parts = append(parts, k+"="+labels[k])
	}
	return strings.Join(parts, ",")
}

// Sweep removes what is left of workload generations that keep does not claim,
// and of validations that no running call of this Platform holds and that are
// older than one can take, so that a [Platform.Validate] of another process
// with the same prefix is left alone. It kills what still runs of a removed
// generation. It returns how many workload generations it removed.
func (p *Platform) Sweep(ctx context.Context, keep func(id string, generation int64) bool) (int, error) {
	if keep == nil {
		return 0, fmt.Errorf("%w: a nil keep would remove everything", ErrInvalidOption)
	}
	objects, generations, err := p.inventory(ctx, "")
	errs := []error{err}
	removed := 0
	for _, name := range slices.Sorted(maps.Keys(generations)) {
		g := generations[name]
		if p.held(name) {
			continue
		}
		if g.id != "" {
			kept := true
			err := p.caller(ctx, "keep", func(context.Context) error {
				kept = keep(g.id, g.generation)
				return nil
			})
			if err != nil {
				// Without an answer nothing is removed.
				errs = append(errs, err)
				continue
			}
			if kept {
				continue
			}
		}
		if g.id == "" && p.young(objects[name]) {
			continue
		}
		if !p.claim(name) {
			continue
		}
		err := p.sweepOne(ctx, g)
		p.release(name)
		switch {
		case err != nil:
			errs = append(errs, err)
		case g.id != "":
			removed++
		}
	}
	if err := errors.Join(errs...); err != nil {
		return removed, fmt.Errorf("kubernetes: sweep: %w", err)
	}
	return removed, nil
}

// young reports whether the objects of a validation may belong to one that
// still runs: the first of them is younger than a validation can take.
func (p *Platform) young(list []found) bool {
	var first time.Time
	for i := range list {
		created, err := time.Parse(time.RFC3339, list[i].meta.CreationTimestamp)
		if err == nil && (first.IsZero() || created.Before(first)) {
			first = created
		}
	}
	return !first.IsZero() && p.clock.Now().Sub(first) < 2*(p.gateTimeout+p.callTimeout)
}

// sweepOne removes a generation, whatever attempts to prepare it left.
func (p *Platform) sweepOne(ctx context.Context, g generation) error {
	objects, _, err := p.inventory(ctx, g.name)
	if err != nil {
		return err
	}
	var nonces []string
	list := objects[g.name]
	for i := range list {
		f := &list[i]
		if n := f.meta.Labels[labelNonce]; !slices.Contains(nonces, n) {
			nonces = append(nonces, n)
		}
	}
	for _, nonce := range nonces {
		g.nonce = nonce
		if err := p.remove(ctx, g, nil); err != nil {
			return err
		}
	}
	return nil
}
