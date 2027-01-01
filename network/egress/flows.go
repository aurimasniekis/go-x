package egress

import (
	"sync"
	"time"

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
	seen     time.Time
}

// flowMemory remembers which flows spent an approval. The gateway does not say
// when a flow ends, so an entry goes when it has not been asked about for
// flowTTL.
type flowMemory struct {
	mu    sync.Mutex
	limit int
	flows map[flowID]approvedFlow
}

// reserve takes a place for a flow, and fails when there is none.
func (m *flowMemory) reserve(key flowID, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.flows) >= m.limit {
		for k, f := range m.flows {
			if now.Sub(f.seen) >= flowTTL {
				delete(m.flows, k)
			}
		}
	}
	if _, ok := m.flows[key]; ok || len(m.flows) >= m.limit {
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

func (m *flowMemory) commit(key flowID, approval, request string, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.flows[key] = approvedFlow{approval: approval, request: request, seen: now}
}

// get returns the approval a flow spent on this request.
func (m *flowMemory) get(key flowID, request string, now time.Time) (string, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f, ok := m.flows[key]
	if !ok || f.approval == "" || f.request != request {
		return "", false
	}
	if now.Sub(f.seen) >= flowTTL {
		delete(m.flows, key)
		return "", false
	}
	f.seen = now
	m.flows[key] = f
	return f.approval, true
}
