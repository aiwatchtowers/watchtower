package handlers

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"

	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/wire"
	"watchtower/internal/macload"
)

type macLoadAsk struct {
	period macload.Period
	at     time.Time
}

// fakeMacLoad records every request.
type fakeMacLoad struct {
	on   bool
	asks []macLoadAsk
}

func (f *fakeMacLoad) On() bool { return f.on }
func (f *fakeMacLoad) Request(p macload.Period, at time.Time) {
	f.asks = append(f.asks, macLoadAsk{p, at})
}

func (e *env) macLoadRequest(params map[string]any, at time.Time) actions.Outcome {
	r := e.request("mac_load_request", nil, params)
	r.Action.CreatedAt = wire.Time{Time: at}
	return e.h.macLoadRequest(context.Background(), r)
}

// The request counts from when the phone made it, and never from later than
// now. The phone holds no grant here.
func TestMacLoadRequest_CountsFromWhenThePhoneAsked(t *testing.T) {
	e := newEnv(t)
	e.linkDevice(false, false, false)
	now := time.Now()
	f := &fakeMacLoad{on: true}
	e.h.d.MacLoad, e.h.d.Clock = f, func() time.Time { return now }

	sent := now.Add(-40 * time.Second)
	wantOutcome(t, e.macLoadRequest(map[string]any{"period": "hour"}, sent), wire.StatusApplied, "")
	wantOutcome(t, e.macLoadRequest(map[string]any{"period": "year"}, now.Add(time.Hour)), wire.StatusApplied, "")
	assert.Equal(t, []macLoadAsk{{macload.PeriodHour, sent}, {macload.PeriodYear, now}}, f.asks)
}

func TestMacLoadRequest_RefusesAnUnknownPeriod(t *testing.T) {
	e := newEnv(t)
	f := &fakeMacLoad{on: true}
	e.h.d.MacLoad = f
	for _, params := range []map[string]any{nil, {"period": ""}, {"period": "decade"}, {"period": 7}, {"period": nil}} {
		wantOutcome(t, e.macLoadRequest(params, time.Now()), wire.StatusFailed, reasonInvalidParams)
	}
	assert.Empty(t, f.asks)
}

func TestMacLoadRequest_RefusedWhileOff(t *testing.T) {
	e := newEnv(t)
	params := map[string]any{"period": "hour"}
	wantOutcome(t, e.macLoadRequest(params, time.Now()), wire.StatusFailed, reasonNotSupported)
	f := &fakeMacLoad{}
	e.h.d.MacLoad = f
	wantOutcome(t, e.macLoadRequest(params, time.Now()), wire.StatusFailed, reasonNotSupported)
	assert.Empty(t, f.asks)
}
