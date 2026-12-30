package actions

import (
	"context"
	"errors"
	"testing"

	"watchtower/internal/hub/transport"
	"watchtower/internal/hub/wire"
)

// TestDispatcher_TuneTurnGetsAReceivedEcho: the phone learns that its
// Watchman message reached the Mac before the handler takes or starts it.
func TestDispatcher_TuneTurnGetsAReceivedEcho(t *testing.T) {
	w := newWorld(t, transport.KindCloudKit)
	var seenBefore string
	w.disp.Register("tune_turn", func(_ context.Context, r Request) Outcome {
		w.sync(w.phone)
		seenBefore = w.phone.Echoes[*r.Action.ActionSeq].Status
		return Outcome{Status: wire.StatusApplied}
	}, KindOptions{})
	seq := w.act("tune_turn")
	w.settle()
	if seenBefore != wire.StatusReceived {
		t.Fatalf("the phone saw %q before the handler ran", seenBefore)
	}
	w.wantEcho(seq, wire.StatusApplied, "")
}

// TestDispatcher_TuneTurnStoppedAfterItsEchoRunsAgain: the received echo
// replaces the phone's record, so a hub that stops before the outcome is
// stored has the message in its held actions: the next pass applies it, the
// order moves on, and the phone sends nothing again. A tune_turn run twice
// answers with its first message, so it is never outcome_unknown.
func TestDispatcher_TuneTurnStoppedAfterItsEchoRunsAgain(t *testing.T) {
	for _, stop := range []string{"crash", "done_commit"} {
		t.Run(stop, func(t *testing.T) {
			eachKind(t, func(t *testing.T, w *world) {
				calls, stopped := 0, false
				w.disp.Register("tune_turn", func(context.Context, Request) Outcome {
					calls++
					if stop == "crash" && !stopped {
						panic("the hub stops mid-apply")
					}
					return Outcome{Status: wire.StatusApplied}
				}, KindOptions{})
				first := w.act("tune_turn")
				second := w.act("test_noop")
				if stop == "done_commit" {
					w.proc.fault = func(point string) error {
						if point == "done" {
							return errors.New("injected commit failure")
						}
						return nil
					}
				}
				func() {
					defer func() { _ = recover() }()
					_, _ = w.proc.Pass(w.ctx)
				}()
				w.proc.fault, stopped = nil, true
				w.sync(w.phone)
				w.wantEcho(first, wire.StatusReceived, "")
				w.settle()
				if calls != 2 {
					t.Fatalf("the handler ran %d times, want 2", calls)
				}
				w.wantEcho(first, wire.StatusApplied, "")
				w.wantEcho(second, wire.StatusApplied, "")
				if d := w.device(w.phone); d.LastAppliedActionSeq != second {
					t.Fatalf("last applied %d, want %d", d.LastAppliedActionSeq, second)
				}
				if n, err := w.st.HeldCount(w.phone.ID().String()); err != nil || n != 0 {
					t.Fatalf("%d held actions left, %v", n, err)
				}
				w.wantEmptyMailbox()
			})
		})
	}
}
