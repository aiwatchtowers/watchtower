package actions

import (
	"context"
	"errors"
	"slices"
	"testing"

	"watchtower/internal/hub/wire"
)

// watchman_start gets the received echo (a launch takes a while), and its
// draft is a session request: an old one expires instead of being answered.
func TestWatchmanStart_KindLists(t *testing.T) {
	if !slices.Contains(ReceivedEchoKinds, "watchman_start") {
		t.Error("watchman_start gets no received echo")
	}
	if !slices.Contains(sessionRequestKinds, "watchman_start_draft") {
		t.Error("watchman_start_draft does not expire as a session request")
	}
}

// A Watchman action read twice gets its stored echo. When the hub stopped
// after the handler and before the outcome was stored, a start, a hand-over, an undo,
// a goal and the phone's goal and instruction edits answer outcome_unknown
// and never run again (a replayed edit would land over a newer one from the
// Mac or the terminal); a Take back runs
// again (its handler ends in the same state), and so do the drafts, which write
// nothing, a chat's start, which finds the chat, and the owner's judgement,
// which the same verdict and text apply again.
func TestWatchmanActions_Replay(t *testing.T) {
	for kind, again := range map[string]bool{
		"watchman_hand_over": false, "watchman_undo_take_back": false, "watchman_goal_set": false, "watchman_take_back": true,
		"watchman_goal_edit": false, "watchman_instruction_edit": false,
		"watchman_goal_draft": true, "watchman_chat_start": true, "watchman_feedback": true,
		"watchman_start": false, "watchman_start_draft": true,
	} {
		t.Run(kind, func(t *testing.T) {
			eachKind(t, func(t *testing.T, w *world) {
				calls := 0
				w.disp.Register(kind, func(context.Context, Request) Outcome {
					calls++
					return Outcome{Status: wire.StatusApplied}
				}, KindOptions{})
				seq := w.act(kind)
				w.settle()
				if err := w.phone.WriteCopy(seq); err != nil {
					t.Fatal(err)
				}
				w.settle()
				if calls != 1 {
					t.Fatalf("a repeat ran the handler: %d calls", calls)
				}
				w.wantEcho(seq, wire.StatusApplied, "")

				seq = w.act(kind)
				w.proc.fault = func(point string) error {
					if point == "done" {
						return errors.New("the hub stops before the outcome is stored")
					}
					return nil
				}
				_, _ = w.proc.Pass(w.ctx)
				w.proc.fault = func(string) error { return nil }
				w.settle()
				if again {
					w.wantEcho(seq, wire.StatusApplied, "")
				} else {
					w.wantEcho(seq, wire.StatusFailed, reasonOutcomeUnknown)
				}
				if want := map[bool]int{true: 3, false: 2}[again]; calls != want {
					t.Fatalf("%d calls, want %d", calls, want)
				}
			})
		})
	}
}
