package hub

import (
	"context"
	"log"
	"time"

	"watchtower/internal/hub/actions"
	"watchtower/internal/hub/slices"
	"watchtower/internal/hub/transport"
)

// HeartbeatCopier copies the heartbeat's stamp into each relay phone's
// mailbox after a restamp (#2771). The publisher's OnSaved calls Notify,
// which never blocks (it runs under the publisher's cycle lock); Run, one
// goroutine on the hub's context, takes the notifies one at a time and
// copies the stamp read at that moment, so notifies that arrive while a copy
// runs fold into one more copy of the newest stamp.
//
// The copy is never the source of truth (the data zone's heartbeat is): a
// failed copy is logged once per failure streak and waits for the next
// restamp. Nothing is kept across a restart: a new copier copies at its
// first notify.
type HeartbeatCopier struct {
	stamp func() time.Time
	copy  func(context.Context, time.Time) (written, failed int, err error)
	ch    chan struct{}
	logf  func(format string, args ...any) // log.Printf; tests swap it

	failing bool // the last copy failed; touched by Run only
}

// NewHeartbeatCopier copies stamp() with copyStamp at each notify.
func NewHeartbeatCopier(stamp func() time.Time, copyStamp func(context.Context, time.Time) (int, int, error)) *HeartbeatCopier {
	return &HeartbeatCopier{stamp: stamp, copy: copyStamp, ch: make(chan struct{}, 1), logf: log.Printf}
}

// Notify asks for a copy. It never blocks: a notify already pending covers
// this one.
func (c *HeartbeatCopier) Notify() {
	select {
	case c.ch <- struct{}{}:
	default:
	}
}

// Run copies at each notify until ctx is done. It returns only after the
// copy in flight has returned.
func (c *HeartbeatCopier) Run(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-c.ch:
		}
		at := c.stamp()
		if at.IsZero() {
			continue
		}
		_, failed, err := c.copy(ctx, at)
		switch {
		case err != nil || failed > 0:
			if !c.failing {
				c.failing = true
				c.logf("hub: heartbeat copy to mailbox failed (%d phones, %s)", failed, copyErrClass(err))
			}
		default:
			c.failing = false
		}
	}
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
// copier.
func onSavedWith(chat func(slices.Kind, string, time.Time, bool), notify func()) func(slices.Kind, string, time.Time, bool) {
	return func(kind slices.Kind, id string, at time.Time, unchanged bool) {
		if chat != nil {
			chat(kind, id, at, unchanged)
		}
		if kind == slices.KindHeartbeat && !unchanged {
			notify()
		}
	}
}

// copyHeartbeat is the copier's copy: the relay processor's CopyHeartbeat
// while the hub runs on the relay, nothing otherwise. The processor is
// resolved at every call, so a desktop hub that moves to the relay copies
// from its next restamp and one that moves to CloudKit stops (the switcher
// keeps the relay processor while relay is configured).
func (h *hubRuntime) copyHeartbeat(ctx context.Context, at time.Time) (int, int, error) {
	if !h.onRelay() {
		return 0, 0, nil
	}
	p := h.relayProcessor()
	if p == nil {
		return 0, 0, nil
	}
	return p.CopyHeartbeat(ctx, at)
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
