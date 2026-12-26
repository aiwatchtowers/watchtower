package hub

import (
	"context"
	"fmt"
	"log"
	"sync"
	"time"

	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/slices"
	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/wire"
)

// heartbeatCopyRetries are the waits before a copy that missed a phone is
// tried again; after the last one it waits for the next notify.
var heartbeatCopyRetries = []time.Duration{5 * time.Second, 30 * time.Second, 2 * time.Minute}

// HeartbeatCopier copies the heartbeat's stamp, with the first-load hint of
// the moment (#3549), into each relay phone's mailbox (#2771). The publisher's
// OnSaved calls Notify with the stamp of the heartbeat it just saved; Refresh
// asks for one more copy of that stamp when only the hint moved. Neither
// blocks (both run under the publisher's cycle lock). Run, one goroutine on
// the hub's context and the only writer of the copies, takes what was asked
// for and copies the newest saved stamp, so whatever arrives while a copy runs
// folds into one more copy. A stamp built but not saved (its save pending or
// failed) is never copied: the copy never runs ahead of the data zone.
//
// The copy is never the source of truth (the data zone's heartbeat is). A
// phone that missed it, failed or skipped, gets it again on
// heartbeatCopyRetries, that phone only; a copy that failed as a whole or went
// without its hint is tried again for every phone. A new notify or refresh
// wins over a waiting retry: it copies to every phone at once and starts the
// schedule again. Failures are logged once per streak. Nothing is kept across
// a restart: a new copier copies at its first notify. A copy that meets a held
// processor writes nothing and says so to no one; whoever releases the
// processor calls Refresh.
type HeartbeatCopier struct {
	copy  func(ctx context.Context, at time.Time, only []string) (actions.HeartbeatCopyResult, error)
	ch    chan struct{}
	logf  func(format string, args ...any)                      // log.Printf; tests swap it
	after func(time.Duration) (c <-chan time.Time, stop func()) // timerAfter; tests swap it

	mu    sync.Mutex
	saved time.Time // the newest stamp given to Notify (zero = none yet)
	asked bool      // a copy was asked for and not taken yet

	failing bool // the last copy failed; touched by Run only
}

// NewHeartbeatCopier copies with copyStamp, whose only names the phones to
// copy to (nil = every phone).
func NewHeartbeatCopier(copyStamp func(ctx context.Context, at time.Time, only []string) (actions.HeartbeatCopyResult, error)) *HeartbeatCopier {
	return &HeartbeatCopier{copy: copyStamp, ch: make(chan struct{}, 1), logf: log.Printf, after: timerAfter}
}

func timerAfter(d time.Duration) (<-chan time.Time, func()) {
	t := time.NewTimer(d)
	return t.C, func() { t.Stop() }
}

// Notify asks for a copy of at, a saved heartbeat's stamp. It never blocks:
// a notify already pending covers this one, and the newer stamp wins. A zero
// stamp asks for nothing.
func (c *HeartbeatCopier) Notify(at time.Time) {
	if at.IsZero() {
		return
	}
	c.mu.Lock()
	if at.After(c.saved) {
		c.saved = at
	}
	c.mu.Unlock()
	c.Refresh()
}

// Refresh asks for one more copy, with the last saved stamp, and for nothing
// while none is saved. It never blocks.
func (c *HeartbeatCopier) Refresh() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.saved.IsZero() {
		return
	}
	c.asked = true
	select {
	case c.ch <- struct{}{}:
	default:
	}
}

// take returns the stamp to copy and whether a copy was asked for since the
// last take.
func (c *HeartbeatCopier) take() (at time.Time, asked bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	asked, c.asked = c.asked, false
	return c.saved, asked
}

// Run copies at each notify, refresh and due retry until ctx is done. It
// returns only after the copy in flight has returned. What is still asked for
// or waiting when ctx ends is not copied, and a copy cut by ctx's end is not
// logged as a failure.
func (c *HeartbeatCopier) Run(ctx context.Context) {
	var (
		retry <-chan time.Time // the running wait (nil = none)
		only  []string         // the phones it is for (nil = every phone)
		tries int              // retries begun since the last notify or refresh
	)
	stop := func() {}
	defer func() { stop() }()
	for {
		due := false
		select {
		case <-ctx.Done():
			return
		case <-c.ch:
		case <-retry:
			due = true
		}
		if ctx.Err() != nil {
			return
		}
		at, asked := c.take()
		if !asked && !due {
			continue // the wake of a notify an earlier turn took: the wait goes on
		}
		stop()
		stop, retry = func() {}, nil
		if asked {
			only, tries = nil, 0
		}
		res, err := c.copy(ctx, at, only)
		if ctx.Err() != nil {
			return
		}
		if !c.settle(res, err) || tries == len(heartbeatCopyRetries) {
			continue
		}
		only = nil
		if !res.NoHint {
			only = append(res.Failed, res.Skipped...) // nil when the copy failed as a whole
		}
		retry, stop = c.after(heartbeatCopyRetries[tries])
		tries++
	}
}

// settle logs a copy that failed, once per streak, and says whether it is to
// be tried again. A skipped phone is no failure: it has not confirmed the
// epoch yet.
func (c *HeartbeatCopier) settle(res actions.HeartbeatCopyResult, err error) (again bool) {
	failed := err != nil || len(res.Failed) > 0 || res.NoHint
	if failed && !c.failing {
		c.logf("hub: heartbeat copy to mailbox failed (%d phones, %s)", len(res.Failed), copyErrClass(err))
	}
	c.failing = failed
	return failed || len(res.Skipped) > 0
}

// copyErrClass is errClass with "none" for a nil error.
func copyErrClass(err error) string {
	if err == nil {
		return "none"
	}
	return errClass(err)
}

// onSavedWith is the publisher's OnSaved: the chat's (nil = none), and a
// heartbeat restamp (a saved heartbeat whose payload changed) notifies the
// copier with stamp(), the source's last built stamp; a changed device_grant
// refreshes the copy, so a phone that just linked gets the hint under its own
// link without waiting for a restamp. OnSaved runs in the
// cycle that built and saved it, under the publisher's cycle lock, and the
// heartbeat source is read only in a cycle, so stamp() is the saved
// payload's UpdatedAt.
func onSavedWith(chat func(slices.Kind, string, time.Time, bool), stamp func() time.Time, notify func(time.Time), refresh func()) func(slices.Kind, string, time.Time, bool) {
	return func(kind slices.Kind, id string, at time.Time, unchanged bool) {
		if chat != nil {
			chat(kind, id, at, unchanged)
		}
		if unchanged {
			return
		}
		if kind == slices.KindHeartbeat {
			notify(stamp())
		}
		if kind == slices.KindDeviceGrant {
			refresh()
		}
	}
}

// copyHeartbeat is the copier's copy: the relay processor's CopyHeartbeat
// while the hub runs on the relay, nothing otherwise (the first-load state is
// not read then either). The processor is resolved at every call, so a desktop
// hub that moves to the relay copies from its next restamp and one that moves
// to CloudKit stops (the switcher keeps the relay processor while relay is
// configured).
//
// The hint is read as the copy runs, never kept: nothing is said when a
// rotation or a new link starts the fill again. FirstLoad runs under the
// processor's pass lock: it takes the publisher's field lock, the switcher's
// and the store, and none of their holders waits for a pass.
func (h *hubRuntime) copyHeartbeat(ctx context.Context, at time.Time, only []string) (actions.HeartbeatCopyResult, error) {
	if !h.onRelay() {
		return actions.HeartbeatCopyResult{}, nil
	}
	p := h.relayProcessor()
	if p == nil {
		return actions.HeartbeatCopyResult{}, nil
	}
	return p.CopyHeartbeat(ctx, at, func() (*wire.FirstLoad, error) {
		fill, err := h.pub.FirstLoad()
		if err != nil {
			return nil, fmt.Errorf("hub: reading the first load: %w", err)
		}
		return firstLoadHint(fill), nil
	}, only)
}

// refreshCopy asks for a heartbeat copy after the processor was released: one
// that ran meanwhile wrote nothing, and no restamp may come for long. A hub
// that is still held otherwise copies nothing now and asks again at that
// release. It never blocks.
func (h *hubRuntime) refreshCopy() {
	if h.copier != nil {
		h.copier.Refresh()
	}
}

// firstLoadHint is fill as the phone reads it; each mailbox adds its own link.
func firstLoadHint(fill slices.FirstLoad) *wire.FirstLoad {
	out := &wire.FirstLoad{Epoch: fill.Epoch, Ready: fill.Ready}
	if fill.Kinds != nil {
		out.Kinds = make(map[string]int, len(fill.Kinds))
		for k, n := range fill.Kinds {
			out.Kinds[string(k)] = n
		}
	}
	for _, k := range fill.Missing {
		out.Missing = append(out.Missing, string(k))
	}
	return out
}

// relayProcessor is the relay transport's processor (nil = none).
func (h *hubRuntime) relayProcessor() *actions.Processor {
	if h.sw != nil {
		return h.sw.Processor(transport.KindRelay)
	}
	if h.tr != nil && h.tr.Kind() == transport.KindRelay {
		return h.proc
	}
	return nil
}
