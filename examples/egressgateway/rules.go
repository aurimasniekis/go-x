package main

import (
	"context"
	_ "embed" // the first access document
	"errors"
	"fmt"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/aurimasniekis/go-x/audit"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
	"github.com/aurimasniekis/go-x/network/egress"
	policy "github.com/aurimasniekis/go-x/policy/core"
	"github.com/aurimasniekis/go-x/policy/live"
	"github.com/aurimasniekis/go-x/policy/revisions"
)

// The two documents. The emergency document only restricts and wins over
// everything in the access document.
const (
	docAccess    = "access"
	docEmergency = "emergency"
)

//go:embed policies/access.yaml
var firstAccess []byte

// liftedEmergency is the emergency document that restricts nothing. Only Lift
// publishes it: an empty or missing form field must not end an incident.
const liftedEmergency = "apiVersion: policy/v1\nid: incident\nrules: []\n"

var errRules = errors.New("rules refused")

// accessSet is the policy set of the access document: its rules as the grant
// layer, and the TLS setting as a guard layer that the document cannot change.
func (n *Node) accessSet(content []byte) (policy.Set, error) {
	grant, err := policy.ParseYAML(content)
	if err != nil {
		return policy.Set{}, err
	}
	// Inspect everything, except that a grant may tunnel these.
	inspection, err := egress.InspectionPolicy("inspection", egress.InspectionSettings{
		Mode:       egress.InspectionRequired,
		Exceptions: n.exceptions(),
	})
	if err != nil {
		return policy.Set{}, err
	}
	return policy.Set{Layers: []policy.Layer{
		{Name: "access", Mode: policy.Grant, Policies: []policy.Policy{grant}},
		{Name: "inspection", Mode: policy.Guard, Policies: []policy.Policy{inspection}},
	}}, nil
}

// emergencyPolicies parses the emergency document. Empty content is an error.
func emergencyPolicies(content []byte) ([]policy.Policy, error) {
	if strings.TrimSpace(string(content)) == "" {
		return nil, fmt.Errorf("%w: the emergency document is empty", errRules)
	}
	p, err := policy.ParseYAML(content)
	if err != nil {
		return nil, err
	}
	return []policy.Policy{p}, nil
}

// restrictsNothing reports whether nothing in force in the policies restricts:
// every policy is disabled, or has neither an enabled rule nor a default that
// does more than allow. It reads what is written, not when a condition matches.
func restrictsNothing(policies []policy.Policy) bool {
	restricts := func(r policy.RuleResult) bool {
		return r.Effect != policy.EffectAllow || len(r.Obligations) > 0
	}
	for i := range policies {
		p := &policies[i]
		if p.Disabled {
			continue
		}
		if p.Default != nil && restricts(*p.Default) {
			return false
		}
		for j := range p.Rules {
			if r := &p.Rules[j]; !r.Disabled && restricts(r.Result) {
				return false
			}
		}
	}
	return true
}

// compile turns a document into rules. It is the check before activation and
// again after loading, since whoever can write the database can skip the first.
// A warning refuses the document: it means a rule does not do what it says.
func (n *Node) compile(ctx context.Context, name string, content []byte) (*egress.Rules, error) {
	var rules *egress.Rules
	switch name {
	case docAccess:
		set, err := n.accessSet(content)
		if err != nil {
			return nil, err
		}
		if rules, err = egress.Compile(ctx, set); err != nil {
			return nil, err
		}
	case docEmergency:
		policies, err := emergencyPolicies(content)
		if err != nil {
			return nil, err
		}
		if rules, err = egress.CompileEmergency(ctx, policies); err != nil {
			return nil, err
		}
	default:
		return nil, fmt.Errorf("%w: unknown document %q", errRules, name)
	}
	if w := rules.Warnings(); len(w) > 0 {
		return nil, fmt.Errorf("%w: %s", errRules, strings.Join(w, "; "))
	}
	return rules, nil
}

func (n *Node) validate(ctx context.Context, name string, content []byte) error {
	_, err := n.compile(ctx, name, content)
	return err
}

// fetch is revisions.Store.Load of one document, or the same over HTTP.
type fetch func(ctx context.Context, have revisions.Head) (revisions.Revision, revisions.Head, error)

// document is one live document of a node.
type document struct {
	name   string
	load   fetch
	maxAge time.Duration
	value  *live.Value[*egress.Rules]

	mu sync.Mutex
	// loaded holds the head of each loaded sequence until it is applied.
	loaded  map[uint64]revisions.Head
	applied revisions.Head // the gateway has been told about it
}

// newDocument joins policy/revisions to policy/live. live.Loader counts in
// sequences and revisions in heads, so the loader keeps the head of what the
// value holds.
func (n *Node) newDocument(name string, load fetch, maxAge time.Duration) (*document, error) {
	d := &document{name: name, load: load, maxAge: maxAge, loaded: map[uint64]revisions.Head{}}
	var held revisions.Head // only the loader touches it, never concurrently
	loader := func(ctx context.Context, have uint64) (live.Snapshot[*egress.Rules], error) {
		var none live.Snapshot[*egress.Rules]
		var known revisions.Head
		if held.Sequence == have {
			known = held
		}
		r, head, err := load(ctx, known)
		if errors.Is(err, revisions.ErrUnchanged) {
			return none, live.ErrUnchanged // must not be wrapped
		}
		if err != nil {
			return none, err
		}
		rules, err := n.compile(ctx, name, r.Content)
		if err != nil {
			return none, err // the current rules stay until they are too old
		}
		if head.Sequence > have {
			held = head
			d.mu.Lock()
			d.loaded[head.Sequence] = head
			d.mu.Unlock()
		}
		return live.Snapshot[*egress.Rules]{Value: rules, Revision: rules.Revision(), Sequence: head.Sequence}, nil
	}
	var err error
	d.value, err = live.New(loader, live.WithMaxAge(maxAge), live.WithInterval(time.Second))
	return d, err
}

// appliedHead is the head that open flows are being decided with.
func (d *document) appliedHead() revisions.Head {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.applied
}

// changed runs when the value swapped: it makes the gateway decide every open
// flow again, and only then counts the revision as applied, so that a report
// never claims a revision the gateway has not heard of.
func (n *Node) changed(d *document, s live.Snapshot[*egress.Rules]) {
	d.apply(s.Sequence, n.gateway.Invalidate)
	n.applied.fire()
}

func (d *document) apply(loaded uint64, invalidate func()) {
	invalidate()
	d.mu.Lock()
	defer d.mu.Unlock()
	if h, ok := d.loaded[loaded]; ok {
		d.applied = h
	}
	// A revision that was replaced before this ran is skipped for good.
	maps.DeleteFunc(d.loaded, func(sequence uint64, _ revisions.Head) bool { return sequence <= loaded })
}

// seed activates the first revision of a document that has none.
func (n *Node) seed(ctx context.Context, name string, content []byte) error {
	_, _, err := n.store.Active(ctx, name)
	if !errors.Is(err, revisions.ErrNotActive) {
		return err
	}
	r, err := n.store.Append(ctx, revisions.Draft{Name: name, Content: content, Author: "startup"}, 0)
	if err != nil {
		return err
	}
	_, err = n.store.Activate(ctx, revisions.Activation{Name: name, Number: r.Number}, n.validate)
	return err
}

// Publish adds content as the next revision of a document and activates it.
// expect is the number of the active revision the author saw, so that two
// editors do not overwrite each other. Empty content is refused, and so is an
// emergency document that restricts nothing: that is Lift.
func (n *Node) Publish(ctx context.Context, name string, content []byte, expect int64) (revisions.Head, error) {
	if strings.TrimSpace(string(content)) == "" {
		return revisions.Head{}, fmt.Errorf("%w: the content is empty", errRules)
	}
	if name == docEmergency {
		p, err := emergencyPolicies(content)
		if err != nil {
			return revisions.Head{}, err
		}
		if restrictsNothing(p) {
			return revisions.Head{}, fmt.Errorf("%w: a document that restricts nothing lifts the emergency; use Lift", errRules)
		}
	}
	return n.activate(ctx, name, content, expect)
}

// Lift ends the emergency: it publishes a document that restricts nothing.
func (n *Node) Lift(ctx context.Context, expect int64) (revisions.Head, error) {
	return n.activate(ctx, docEmergency, []byte(liftedEmergency), expect)
}

func (n *Node) activate(ctx context.Context, name string, content []byte, expect int64) (revisions.Head, error) {
	var none revisions.Head
	d, ok := n.documents[name]
	if n.store == nil || !ok {
		return none, fmt.Errorf("%w: %q cannot be written here", errRules, name)
	}
	// Check before appending, so that a typo leaves no revision behind.
	if err := n.validate(ctx, name, content); err != nil {
		return none, err
	}
	_, active, err := n.store.Active(ctx, name)
	if err != nil {
		return none, err
	}
	if active.Number != expect {
		return none, fmt.Errorf("%w: revision %d is active, not %d", revisions.ErrConflict, active.Number, expect)
	}
	// The latest number can be above the active one after a failed activation.
	latest, err := n.store.Latest(ctx, name)
	if err != nil {
		return none, err
	}
	who, _ := audit.ActorFrom(ctx)
	r, err := n.store.Append(ctx, revisions.Draft{Name: name, Content: content, Author: who.ID}, latest)
	if err != nil {
		return none, err
	}
	event := audit.Event{
		Action: "policy.publish.attempt", Target: audit.Target{Kind: "document", ID: name},
		Details: map[string]any{"number": r.Number, "digest": r.Digest},
	}
	// Record the attempt first: a change that cannot be recorded does not
	// happen. The outcome is an event of its own, since the audit buffer and
	// the policy database do not commit together.
	if err := n.audit.recorder.Record(context.WithoutCancel(ctx), event); err != nil {
		return none, err
	}
	head, err := n.store.Activate(ctx, revisions.Activation{Name: name, Number: r.Number, ExpectActive: expect}, n.validate)
	event.Action = "policy.activate"
	if err != nil {
		event.Outcome = audit.OutcomeFailure
	}
	if recordErr := n.audit.recorder.Record(context.WithoutCancel(ctx), event); recordErr != nil {
		n.log.Error("the outcome of an activation is not recorded", "document", name, "error", recordErr.Error())
	}
	if err != nil {
		return none, err
	}
	// This process does not wait for its next poll. A failure here is not one
	// of the publication: the value retries, and refuses when it gets too old.
	if _, err := d.value.GetFresh(ctx, 0); err != nil {
		n.log.Warn("the new revision is not loaded yet", "document", name, "error", err.Error())
	}
	return head, nil
}

// Question is what Explain is asked about.
type Question struct {
	Workload string // the gateway identity, such as "acme/build-agent"
	Action   string // egress.ActionRequest, ActionConnect or ActionResolve
	Method   string // for a request
	Scheme   string
	Host     string
	Port     int
	Path     string
}

// Explain says how the current documents decide a question, rule by rule.
//
// egress.Rules cannot explain itself, so this compiles the same layers once
// more with policy/core and builds egress.Input by hand. It is a second
// evaluation for people to read: it does not file approvals, and the decision
// that counts is the Decider's. It explains the active revisions, which a
// gateway may not have applied yet.
func (n *Node) Explain(ctx context.Context, q Question) (policy.Decision, string, error) {
	var none policy.Decision
	id, ok := n.identity(q.Workload)
	if !ok {
		return none, "", fmt.Errorf("%w: unknown workload %q", errRules, q.Workload)
	}
	for _, w := range n.workloads {
		if w.id() != q.Workload {
			continue
		}
		// No rule is asked about a workload whose lease has ended.
		if _, err := n.identities.Validate(ctx, w.lease.ID); err != nil {
			return none, "", fmt.Errorf("%w: every request of %s is refused: %w", errRules, q.Workload, err)
		}
	}
	content := map[string][]byte{}
	for name := range n.documents {
		r, err := n.activeDocument(ctx, name)
		if err != nil {
			return none, "", err
		}
		content[name] = r
	}
	set, err := n.accessSet(content[docAccess])
	if err != nil {
		return none, "", err
	}
	emergency, err := emergencyPolicies(content[docEmergency])
	if err != nil {
		return none, "", err
	}
	if !restrictsNothing(emergency) {
		set.Layers = append(set.Layers, policy.Layer{Name: docEmergency, Mode: policy.Guard, Policies: emergency})
	}
	engine, err := policy.New(append(egress.ObligationTypes(), policy.WithStandardFunctions())...)
	if err != nil {
		return none, "", err
	}
	schema, err := egress.Schema()
	if err != nil {
		return none, "", err
	}
	program, err := engine.Compile(ctx, set, schema)
	if err != nil {
		return none, "", err
	}
	decision, trace, err := program.Explain(ctx, input(id, q))
	// An indeterminate decision still has a trace that says why.
	return decision, trace.Text(), err
}

// input is the Input the Decider would judge for q: host names in lower case
// without a final dot, and no port for a name to resolve.
func input(id gateway.Identity, q Question) egress.Input {
	q.Host = strings.ToLower(strings.TrimSuffix(q.Host, "."))
	if q.Action == egress.ActionResolve {
		q.Port = 0
	}
	in := egress.Input{
		Action:      q.Action,
		Subject:     egress.Subject{ID: id.ID, Tenant: id.Tenant, Attributes: id.Attributes},
		Destination: egress.Destination{Host: q.Host, Port: q.Port},
	}
	if q.Action == egress.ActionRequest {
		in.Request = &egress.Request{Method: q.Method, Scheme: q.Scheme, Path: q.Path, Resource: map[string]string{}}
	}
	return in
}

// activeDocument reads the active content from wherever this node reads it.
func (n *Node) activeDocument(ctx context.Context, name string) ([]byte, error) {
	r, _, err := n.documents[name].load(ctx, revisions.Head{})
	return r.Content, err
}
