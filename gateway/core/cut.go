package gateway

import "errors"

// Flow describes an open flow to [Gateway.CutWhere].
type Flow struct {
	Identity Identity
	// Operation is what the flow was decided on, without BodyDigest. A
	// connection of a transparent listener that has not named a server yet,
	// and a plain HTTP connection, have only Identity, Entry, Port and
	// Protocol set.
	Operation Operation
	// Credential is the reference of the credential the flow uses, or "".
	Credential string
	// Revision is the policy revision of the latest decision that let the
	// flow run, or "".
	Revision string
}

var errCut = errors.New("gateway: cut")

// CutWhere cuts every open flow that match selects, without asking the
// Decider, and returns how many it cut. Flows that are still being decided are
// included, with no Credential or Revision yet. Cutting a connection also cuts
// the requests in it, whether or not match selects them.
//
// It does not keep anything out afterwards: withdraw what the flow relied on at
// its source first, such as the credential binding or the certificate
// authority. match is called on the caller's goroutine without a lock of the
// gateway; it must not change the maps it is given.
func (g *Gateway) CutWhere(match func(Flow) bool) int {
	if match == nil {
		return 0
	}
	g.mu.Lock()
	open := make(map[*flow]Flow, len(g.flows))
	for f := range g.flows {
		open[f] = f.seen
	}
	g.mu.Unlock()
	var selected []*flow
	for f, seen := range open {
		if match(seen) {
			selected = append(selected, f)
		}
	}
	return cut(selected, errCut)
}

// cut cancels the flows that are not cut yet and returns how many those were.
// All are counted before the first is canceled: canceling a connection cancels
// the requests in it.
func cut(flows []*flow, cause error) int {
	var open []*flow
	for _, f := range flows {
		if f.ctx.Err() == nil {
			open = append(open, f)
		}
	}
	for _, f := range open {
		f.cancel(cause)
	}
	return len(open)
}

// describe records what CutWhere sees of a flow.
func (g *Gateway) describe(f *flow, op Operation) {
	op.BodyDigest = nil
	g.mu.Lock()
	defer g.mu.Unlock()
	f.seen.Identity, f.seen.Operation = f.identity, op
}

// decided records the decision a flow runs under, if no change of policy came
// after it was asked for. generation is that of the gateway then.
func (g *Gateway) decided(f *flow, generation uint64, v Verdict) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.generation != generation {
		return false
	}
	f.running, f.generation = true, generation
	f.seen.Revision = v.Revision
	// A connection uses no credential itself: each request in it does.
	if f.seen.Operation.Protocol != ProtocolConnect {
		f.seen.Credential = v.Credential
	}
	return true
}

// confirmed records that a running flow was allowed again.
func (g *Gateway) confirmed(f *flow, generation uint64, v Verdict) {
	g.mu.Lock()
	defer g.mu.Unlock()
	f.generation = generation
	f.seen.Revision = v.Revision
}
