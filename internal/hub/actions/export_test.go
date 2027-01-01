package actions

import (
	"testing"

	"watchtower/internal/hub/hubtest"
	"watchtower/internal/hub/state"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/wire"
)

// OutsideWorld is a world for the tests of package actions_test, which run
// the processor with the real handlers (they import this package).
type OutsideWorld struct {
	Dispatcher *Dispatcher // only test_noop is registered
	Store      *state.Store
	Phone      *hubtest.Phone
	// Send queues and writes the phone's action and answers its seq.
	Send func(wire.ActionRequest) uint64
	// Pass is one hub pass; Settle runs the hub and the phone until neither
	// has anything to do.
	Pass   func() PassReport
	Settle func()
	// Applied is the kinds of the read_applied samples, in order.
	Applied func() []string
}

// NewOutsideWorld is newWorld over the relay with a dispatcher of its own.
func NewOutsideWorld(t *testing.T) *OutsideWorld {
	t.Helper()
	w := newWorld(t, transport.KindRelay)
	w.disp = NewDispatcher()
	w.disp.Register("test_noop", w.recording(Outcome{Status: wire.StatusApplied}), KindOptions{})
	w.proc.cfg.Dispatcher = w.disp
	lat := &fakeLatency{}
	w.proc.cfg.Latency = lat
	return &OutsideWorld{
		Dispatcher: w.disp, Store: w.st, Phone: w.phone, Send: w.send, Pass: w.pass, Settle: w.settle,
		Applied: func() []string {
			var kinds []string
			for _, c := range lat.calls {
				kinds = append(kinds, c.action)
			}
			return kinds
		},
	}
}
