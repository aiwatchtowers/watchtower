package hub

import (
	"context"
	"time"

	"watchtower/internal/hub/slices"
	"watchtower/internal/hub/slices/sources"
	"watchtower/internal/macload"
)

const (
	macLoadEveryRelay  = 5 * time.Second
	macLoadEveryICloud = 30 * time.Second
	// macLoadEveryChart is also how often the published payloads are saved.
	macLoadEveryChart = time.Minute
)

// macLoadTimer republishes the Mac's load while a phone's request counts.
// With none it only waits for the next one: nothing is measured.
type macLoadTimer struct {
	src     *sources.MacLoad
	onRelay func() bool
	now     func() time.Time
	publish func(kinds ...slices.Kind)

	// When each was last done, for as long as a phone looks.
	measured, saved time.Time
	charted         map[macload.Period]time.Time
}

// run works until ctx ends, and saves what is published then.
func (t *macLoadTimer) run(ctx context.Context) {
	defer t.src.Save()
	for {
		var next <-chan time.Time
		if wait, looking := t.check(ctx); looking {
			next = time.After(wait)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.src.Wake():
		case <-next:
		}
	}
}

// check refreshes and publishes what is due, and says when to check again;
// false when no phone looks.
func (t *macLoadTimer) check(ctx context.Context) (wait time.Duration, looking bool) {
	now := t.now().Round(0) // wall time only: a Mac's sleep counts too
	periods := t.src.Asked(now)
	if len(periods) == 0 {
		t.src.Save()
		t.measured, t.saved, t.charted = time.Time{}, time.Time{}, nil
		return 0, false
	}
	if t.charted == nil {
		t.saved, t.charted = now, map[macload.Period]time.Time{}
	}
	every := macLoadEveryICloud
	if t.onRelay() {
		every = macLoadEveryRelay
	}
	changed := false
	if due(t.measured, now, every) {
		t.measured = now
		changed = t.src.RefreshNow(ctx)
	}
	for _, p := range periods {
		if due(t.charted[p], now, macLoadEveryChart) {
			t.charted[p] = now
			changed = t.src.RefreshHistory(p) || changed
		}
	}
	if changed {
		t.publish(slices.KindMacLoad)
	}
	if due(t.saved, now, macLoadEveryChart) {
		t.saved = now
		t.src.Save()
	}
	return min(every, max(0, every-t.now().Round(0).Sub(t.measured))), true
}

// due says whether every has passed since last. A clock set back makes it due.
func due(last, now time.Time, every time.Duration) bool {
	passed := now.Sub(last)
	return last.IsZero() || passed < 0 || passed >= every
}

// followMacLoad tells the phones when the owner turned mac_load on or off:
// the capability, and the records that go with the switch. The supervisor
// calls it on its own tick.
func (h *hubRuntime) followMacLoad() {
	w := h.wiring
	if w == nil || w.macLoad == nil {
		return
	}
	if on := w.macLoad.On(); on != w.macLoadOn {
		w.macLoadOn = on
		h.publishSoon(slices.KindHeartbeat, slices.KindMacLoad)
	}
}
