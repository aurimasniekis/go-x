package egress

import (
	"sync"
	"time"

	approval "github.com/aurimasniekis/go-x/approval/core"
	gateway "github.com/aurimasniekis/go-x/gateway/core"
)

// flowTTL is how long a flow is remembered after its last decision.
const flowTTL = 5 * time.Minute

type flowID struct{ tenant, identity, flow string }

func flowKey(op gateway.Operation) flowID {
	return flowID{op.Identity.Tenant, op.Identity.ID, op.FlowID}
}

type approvedFlow struct {
	approval string // "" while the approval is being spent
	request  string
	under    approval.Requirement // what it was spent under
	use      int                  // which of its uses this was
	seen     time.Time
}

// flowMemory remembers which flows spent an approval. The gateway does not say
// when a flow ends, so an entry goes when it has not been asked about for
// flowTTL.
type flowMemory struct {
	mu          sync.Mutex
	limit       int
	tenantLimit int
	flows       map[flowID]approvedFlow
}

// full reports whether there is no place for a flow of the tenant.
func (m *flowMemory) full(tenant string) bool {
	if len(m.flows) >= m.limit {
		return true
	}
	held := 0
	for k := range m.flows {
		if k.tenant == tenant {
			held++
		}
	}
	return held >= m.tenantLimit
}

// reserve takes a place for a flow, and fails when there is none.
func (m *flowMemory) reserve(key flowID, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.full(key.tenant) {
		for k := range m.flows {
			if now.Sub(m.flows[k].seen) >= flowTTL {
				delete(m.flows, k)
			}
		}
	}
	if _, ok := m.flows[key]; ok || m.full(key.tenant) {
		return false
	}
	if m.flows == nil {
		m.flows = map[flowID]approvedFlow{}
	}
	m.flows[key] = approvedFlow{seen: now}
	return true
}

func (m *flowMemory) release(key flowID) {
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.flows, key)
}

func (m *flowMemory) commit(key flowID, f approvedFlow) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.flows[key] = f
}

// get returns what a flow spent on this request.
func (m *flowMemory) get(key flowID, request string, now time.Time) (approvedFlow, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.flows[key]
	if !ok || f.approval == "" || f.request != request {
		return approvedFlow{}, false
	}
	if now.Sub(f.seen) >= flowTTL {
		delete(m.flows, key)
		return approvedFlow{}, false
	}
	f.seen = now
	m.flows[key] = f
	return f, true
}
