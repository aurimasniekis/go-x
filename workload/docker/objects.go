package docker

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// The labels of everything the platform creates. It sets every one of them on
// every object, also when empty: a container takes over the labels of its
// image that it does not set itself.
const (
	labelNamespace  = "com.github.aurimasniekis.go-x.docker."
	labelOwner      = labelNamespace + "owner" // the name prefix
	labelID         = labelNamespace + "id"    // the workload; empty for a preflight
	labelGeneration = labelNamespace + "generation"
	labelRun        = labelNamespace + "run"      // the preflight; empty for a workload
	labelInstance   = labelNamespace + "instance" // the Prepare or preflight that made it
	labelBinary     = labelNamespace + "binary"   // on the helper image
)

// workload is one generation of a workload, or one preflight.
type workload struct {
	id         string
	generation int64
	run        string // the preflight; empty for a workload
}

// objectSet names and labels the objects of one Prepare or preflight.
type objectSet struct {
	base   string
	labels map[string]string
}

// base is what the names of the objects of a workload begin with.
func (p *Platform) base(w workload) string {
	if w.run != "" {
		return p.prefix + "-check-" + w.run
	}
	sum := sha256.Sum256([]byte(w.id))
	return p.prefix + "-" + hex.EncodeToString(sum[:8]) + "-" + strconv.FormatInt(w.generation, 10)
}

// objects returns a new set, whose instance label no other one has.
func (p *Platform) objects(w workload) objectSet {
	return objectSet{base: p.base(w), labels: map[string]string{
		labelOwner: p.prefix, labelID: w.id, labelGeneration: strconv.FormatInt(w.generation, 10),
		labelRun: w.run, labelInstance: randomHex(8), labelBinary: "",
	}}
}

func (o objectSet) name(role string) string { return o.base + "-" + role }

// roles are the ends of the names of what the platform creates.
var roles = regexp.MustCompile(`^(net|files|relay|sock|pipe|fill|holder|workload|outside|near|canary6?|neighbor|probe-[0-9a-f]{6})$`)

// randomHex returns 2n hexadecimal digits.
func randomHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b) // never fails
	return hex.EncodeToString(b)
}

// held is an object that exists on the engine.
type held struct {
	kind   string // "container", "network" or "volume"
	id     string // what removes it
	name   string
	labels map[string]string
}

// owned reports whether an object is one that this platform made, and for
// which workload: labels alone can be copied, so its name has to be the one
// that the labels give.
func (p *Platform) owned(h held) (workload, bool) {
	for _, label := range []string{labelOwner, labelID, labelGeneration, labelRun, labelInstance} {
		if _, ok := h.labels[label]; !ok {
			return workload{}, false
		}
	}
	generation, err := strconv.ParseInt(h.labels[labelGeneration], 10, 64)
	w := workload{id: h.labels[labelID], generation: generation, run: h.labels[labelRun]}
	if err != nil || h.labels[labelOwner] != p.prefix || h.labels[labelInstance] == "" || (w.id == "") == (w.run == "") {
		return w, false
	}
	role, ok := strings.CutPrefix(h.name, p.base(w)+"-")
	return w, ok && roles.MatchString(role)
}

// list returns what this platform made that has the labels, containers first,
// then networks, then volumes: the order in which they can be removed.
func (p *Platform) list(ctx context.Context, labels map[string]string) ([]held, error) {
	filter := []string{labelOwner + "=" + p.prefix}
	for k, v := range labels {
		if k != labelOwner {
			filter = append(filter, k+"="+v)
		}
	}
	slices.Sort(filter)
	encoded, err := json.Marshal(map[string][]string{"label": filter})
	if err != nil {
		return nil, fmt.Errorf("docker: encode filter: %w", err)
	}
	query := url.Values{"filters": {string(encoded)}}

	var containers []struct {
		ID     string `json:"Id"`
		Names  []string
		Labels map[string]string
	}
	all := url.Values{"filters": query["filters"], "all": {"1"}}
	if err := p.api.get(ctx, "/containers/json", all, &containers); err != nil {
		return nil, err
	}
	var networks []networkInspect
	if err := p.api.get(ctx, "/networks", query, &networks); err != nil {
		return nil, err
	}
	var volumes struct {
		Volumes []volumeCreate
	}
	if err := p.api.get(ctx, "/volumes", query, &volumes); err != nil {
		return nil, err
	}

	var out []held
	add := func(h held) {
		if _, ok := p.owned(h); ok {
			out = append(out, h)
		}
	}
	for _, c := range containers {
		name := c.ID
		if len(c.Names) > 0 {
			name = strings.TrimPrefix(c.Names[0], "/")
		}
		add(held{kind: "container", id: c.ID, name: name, labels: c.Labels})
	}
	for _, n := range networks {
		add(held{kind: "network", id: n.ID, name: n.Name, labels: n.Labels})
	}
	for _, v := range volumes.Volumes {
		add(held{kind: "volume", id: v.Name, name: v.Name, labels: v.Labels})
	}
	return out, nil
}

// removeAll removes the objects in order and returns every failure.
func (p *Platform) removeAll(ctx context.Context, objects []held) error {
	var errs []error
	for _, h := range objects {
		var err error
		switch h.kind {
		case "container":
			err = p.removeContainer(ctx, h.id)
		case "network":
			err = p.removeNetwork(ctx, h.id)
		default:
			err = p.api.mutate(ctx, http.MethodDelete, "/volumes/"+url.PathEscape(h.id), url.Values{"force": {"1"}}, nil, nil)
		}
		if err != nil && !isStatus(err, http.StatusNotFound) {
			errs = append(errs, fmt.Errorf("docker: remove %s %s: %w", h.kind, clean(h.name), err))
		}
	}
	return errors.Join(errs...)
}

// removeContainer kills and removes a container with its anonymous volumes.
func (p *Platform) removeContainer(ctx context.Context, id string) error {
	err := p.api.mutate(ctx, http.MethodDelete, "/containers/"+url.PathEscape(id),
		url.Values{"force": {"1"}, "v": {"1"}}, nil, nil)
	if isStatus(err, http.StatusNotFound) {
		return nil
	}
	return err
}

// removeNetwork removes a network, first detaching what someone else attached.
func (p *Platform) removeNetwork(ctx context.Context, id string) error {
	path := "/networks/" + url.PathEscape(id)
	err := p.api.mutate(ctx, http.MethodDelete, path, nil, nil, nil)
	if err == nil || isStatus(err, http.StatusNotFound) {
		return nil
	}
	var n networkInspect
	if ierr := p.api.get(ctx, path, nil, &n); ierr != nil {
		return err
	}
	for container := range n.Containers {
		// The removal below says whether this worked.
		_ = p.api.mutate(ctx, http.MethodPost, path+"/disconnect", nil,
			map[string]any{"Container": container, "Force": true}, nil)
	}
	return p.api.mutate(ctx, http.MethodDelete, path, nil, nil, nil)
}

// remove removes everything that one Prepare or preflight made. It does not
// end with the caller's context.
func (p *Platform) remove(ctx context.Context, set objectSet) error {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*p.callTimeout)
	defer cancel()
	objects, err := p.list(ctx, set.labels)
	if err != nil {
		return fmt.Errorf("docker: cannot remove %s, Sweep removes it later: %w", set.base, err)
	}
	if err := p.removeAll(ctx, objects); err != nil {
		return fmt.Errorf("docker: cannot remove all of %s, Sweep removes it later: %w", set.base, err)
	}
	return nil
}

// isolated are the options of a network without an address of the host.
func isolatedOptions() map[string]string {
	return map[string]string{
		"com.docker.network.bridge.gateway_mode_ipv4": "isolated",
		"com.docker.network.bridge.gateway_mode_ipv6": "isolated",
	}
}

// subnetAttempts is how often a subnet of the pool is tried.
const subnetAttempts = 64

// subnet picks a /29 of the pool that does not hold the gateway.
func (p *Platform) subnet() netip.Prefix {
	size := uint32(1) << (29 - p.pool.Bits())
	base := p.pool.Addr().As4()
	for {
		var b [4]byte
		_, _ = rand.Read(b[:]) // never fails
		offset := (binary.BigEndian.Uint32(b[:]) % size) * 8
		var a [4]byte
		binary.BigEndian.PutUint32(a[:], binary.BigEndian.Uint32(base[:])+offset)
		prefix := netip.PrefixFrom(netip.AddrFrom4(a), 29)
		if !prefix.Contains(p.gateway.Address.Addr().Unmap()) {
			return prefix
		}
	}
}

// host returns the n-th address of a subnet.
func host(prefix netip.Prefix, n int) netip.Addr {
	a := prefix.Masked().Addr()
	for range n {
		a = a.Next()
	}
	return a
}

// createNetwork creates a network on the wanted subnet, or, when want is not
// valid, on a free one of the pool. It returns [ErrExists] when a network of
// this name exists.
func (p *Platform) createNetwork(ctx context.Context, n networkCreate, want netip.Prefix) (id string, subnet netip.Prefix, err error) {
	for range subnetAttempts {
		subnet = want
		if !want.IsValid() {
			subnet = p.subnet()
		}
		first := ipamConfig{Subnet: subnet.String()}
		if !n.Internal {
			// Engine 28 reports a gateway only when it was asked for, and the
			// preflight needs the address.
			first.Gateway = host(subnet, 1).String()
		}
		n.IPAM.Config = append([]ipamConfig{first}, n.IPAM.Config...)
		var out created
		err = p.api.mutate(ctx, http.MethodPost, "/networks/create", nil, n, &out)
		n.IPAM.Config = n.IPAM.Config[1:]
		switch {
		case err == nil:
			return out.ID, subnet, nil
		case says(err, "already exists"):
			return "", subnet, fmt.Errorf("%w: %w", ErrExists, err)
		case want.IsValid() || !says(err, "overlap"):
			return "", subnet, err
		}
	}
	return "", subnet, fmt.Errorf("docker: no free subnet in %s: %w", p.pool, err)
}

// createVolume creates a volume. The engine gives back a volume of this name
// that exists already; that is [ErrExists].
func (p *Platform) createVolume(ctx context.Context, set objectSet, role string) (string, error) {
	name := set.name(role)
	var out volumeCreate
	err := p.api.mutate(ctx, http.MethodPost, "/volumes/create", nil, volumeCreate{Name: name, Labels: set.labels}, &out)
	if err == nil && out.Labels[labelInstance] != set.labels[labelInstance] {
		return "", fmt.Errorf("%w: a volume of its name exists", ErrExists)
	}
	return name, err
}

// createContainer creates a container. It returns [ErrExists] when one of this
// name exists.
func (p *Platform) createContainer(ctx context.Context, set objectSet, role string, c containerCreate) (string, error) {
	c.Labels = set.labels
	c.HostConfig.LogConfig = p.logConfig()
	var out created
	err := p.api.mutate(ctx, http.MethodPost, "/containers/create", url.Values{"name": {set.name(role)}}, c, &out)
	if isStatus(err, http.StatusConflict) {
		return "", fmt.Errorf("%w: %w", ErrExists, err)
	}
	return out.ID, err
}

func (p *Platform) startContainer(ctx context.Context, id string) error {
	return p.api.mutate(ctx, http.MethodPost, "/containers/"+id+"/start", nil, nil, nil)
}

func (p *Platform) inspect(ctx context.Context, id string) (containerInspect, error) {
	var c containerInspect
	err := p.api.get(ctx, "/containers/"+id+"/json", nil, &c)
	return c, err
}

func (p *Platform) inspectNetwork(ctx context.Context, id string) (networkInspect, error) {
	var n networkInspect
	err := p.api.get(ctx, "/networks/"+url.PathEscape(id), nil, &n)
	return n, err
}
