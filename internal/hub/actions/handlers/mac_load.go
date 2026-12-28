package handlers

import (
	"context"
	"slices"
	"time"

	"watchtower/internal/hub/actions"
	"watchtower/internal/macload"
)

// macLoadRequestKind asks the hub to publish this Mac's load for a while.
const macLoadRequestKind = "mac_load_request"

const (
	macLoadOffMessage    = "Mac load is off on this Mac."
	macLoadPeriodMessage = "There is no such period."
)

// MacLoadRequests is the mac_load slice's side of mac_load_request.
type MacLoadRequests interface {
	On() bool
	Request(p macload.Period, at time.Time)
}

// macLoadRequest starts or prolongs publishing the load and the chart of
// params.period. It only reads, so it needs no grant. A request that arrives
// too late is applied and starts nothing.
func (h *Handlers) macLoadRequest(_ context.Context, r actions.Request) actions.Outcome {
	if h.d.MacLoad == nil || !h.d.MacLoad.On() {
		return failed(reasonNotSupported, macLoadOffMessage)
	}
	name, _ := stringParam(r, "period")
	period := macload.Period(name)
	if !slices.Contains(macload.Periods, period) {
		return failed(reasonInvalidParams, macLoadPeriodMessage)
	}
	h.d.MacLoad.Request(period, h.askedAt(r))
	return applied(nil)
}
