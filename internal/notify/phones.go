package notify

import (
	"log"
	"sync/atomic"
)

// PhoneCounter counts the phones linked to the hub. The tower process has no
// phone table: the hub sets the count function while it runs, and the tower's
// notifications.get reads it. Its zero value is ready and counts 0.
type PhoneCounter struct {
	fn      atomic.Pointer[func() (int, error)]
	failing atomic.Bool
}

// Set installs fn as the count; nil goes back to counting 0.
func (p *PhoneCounter) Set(fn func() (int, error)) {
	if fn == nil {
		p.fn.Store(nil)
		return
	}
	p.fn.Store(&fn)
}

// Count returns the number of linked phones: 0 when no count is set or it
// fails. A failure is logged once per run of failures.
func (p *PhoneCounter) Count() int {
	fn := p.fn.Load()
	if fn == nil {
		return 0
	}
	n, err := (*fn)()
	if err != nil {
		if !p.failing.Swap(true) {
			log.Printf("notify: counting the linked phones failed: %v", err)
		}
		return 0
	}
	p.failing.Store(false)
	return n
}

// PhoneScope says whether the phone gets only kinds of category agents
// (MobileSync workbench_only). The hub sets it while it runs; its zero value
// is ready and says false, which is also the answer while the hub is off.
type PhoneScope struct {
	limited atomic.Bool
}

// Set records whether the phone is limited to agent alerts.
func (p *PhoneScope) Set(limitedToAgents bool) { p.limited.Store(limitedToAgents) }

// LimitedToAgents reports whether the phone gets only kinds of category
// agents.
func (p *PhoneScope) LimitedToAgents() bool { return p.limited.Load() }
