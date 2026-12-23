package a2a

import "sync"

// Capability is the late-bound holder of an agent's A2A delegation face:
// the executor that runs delegated tasks and the discovery cards the tools
// offer. Hosts construct it empty at build time (WithAgent2Agent), then
// Store the runtime halves once the serving host exists — the scheduled
// slot pattern. The transport is whatever the stored executor implements
// (in-process or wire); the capability itself never knows.
//
// The zero capability (never stored) answers "unavailable": builds stay
// valid, the tools degrade instead of no-op'ing.
type Capability struct {
	mu    sync.Mutex
	exec  Executor
	cards []AgentCard
}

// Store installs the runtime halves. Called once, after the host that owns
// sessions/queues (in-process mode) or the dialed peers (wire mode) exist.
func (c *Capability) Store(exec Executor, cards []AgentCard) {
	c.mu.Lock()
	c.exec, c.cards = exec, cards
	c.mu.Unlock()
}

// SetExecutor swaps the executor while keeping the discovery cards — the
// assembly upgrade path (a host that starts in-process and later learns
// of a relay directory wraps its executor in routing).
func (c *Capability) SetExecutor(exec Executor) {
	c.mu.Lock()
	c.exec = exec
	c.mu.Unlock()
}

// SetCards refreshes the discovery cards while keeping the executor —
// presence churn (peers coming and going) without re-dialing.
func (c *Capability) SetCards(cards []AgentCard) {
	c.mu.Lock()
	c.cards = cards
	c.mu.Unlock()
}

// Get returns the stored executor and discovery cards (nil when the
// capability is still an empty shell — tools answer "unavailable").
func (c *Capability) Get() (Executor, []AgentCard) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.exec, c.cards
}

// card returns the discovery card matching a workspace name (case
// insensitive), if present.
func (c *Capability) card(name string) (AgentCard, bool) {
	_, cards := c.Get()
	for _, card := range cards {
		if equalFold(card.Name, name) {
			return card, true
		}
	}
	return AgentCard{}, false
}

func equalFold(a, b string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := 0; i < len(a); i++ {
		ca, cb := a[i], b[i]
		if 'A' <= ca && ca <= 'Z' {
			ca += 'a' - 'A'
		}
		if 'A' <= cb && cb <= 'Z' {
			cb += 'a' - 'A'
		}
		if ca != cb {
			return false
		}
	}
	return true
}
