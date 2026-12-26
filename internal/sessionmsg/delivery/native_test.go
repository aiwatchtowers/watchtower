package delivery

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"watchtower/internal/askanswer"
	"watchtower/internal/db"
	"watchtower/internal/hub/actions/handlers"
	"watchtower/internal/sessionhost"
	"watchtower/internal/sessionline"
	"watchtower/internal/sessionmsg"
)

// P17: only a peer's message, a finish line and a failure line may go
// through the receiver's own channel; the rest, and any unknown kind, paste.
func TestNativeKindsTable(t *testing.T) {
	from := sql.NullInt64{Int64: 1, Valid: true}
	goal := sql.NullInt64{Int64: 7, Valid: true}
	for _, c := range []struct {
		name string
		m    db.SessionMessage
		want bool
	}{
		{"peer message", db.SessionMessage{Kind: sessionmsg.KindMessage, FromSessionID: from, Text: "hi"}, true},
		{"finish line", db.SessionMessage{Kind: sessionmsg.KindFinished, FromSessionID: from}, true},
		{"failure line", db.SessionMessage{Kind: sessionmsg.KindFailure, FromSessionID: from}, true},
		{"deliverer's notice", db.SessionMessage{Kind: sessionmsg.KindFailure, FromSessionID: from, Notice: true}, true},
		{"goal chat message", db.SessionMessage{Kind: sessionmsg.KindMessage, FromSessionID: from, Text: "hi", GoalTargetID: goal}, false},
		{"owner chat line", db.SessionMessage{Kind: sessionmsg.KindMessage, FromSessionID: from, Text: sessionmsg.OwnerChatHeader + "\nhi"}, false},
		{"owner's line, no sender", db.SessionMessage{Kind: sessionmsg.KindMessage, Text: "hi"}, false},
		{"invented kind", db.SessionMessage{Kind: "brand_new", FromSessionID: from}, false},
	} {
		assert.Equal(t, c.want, goesNative(c.m), c.name)
	}

	// The request carries it.
	w := newWorld(t)
	a, b := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	w.port.setRun(b, runStart, true)
	w.queue(t, sessionmsg.KindMessage, a, b, "hello")
	w.del.Tick(t.Context())
	require.Len(t, w.port.deliveries(), 1)
	assert.True(t, w.port.deliveries()[0].AllowNative)
}

// P16: an unconfirmed native line fails its row at once and tells the
// sender with the exact text; it is never sent again, not by a new daemon.
func TestUnknownFailsTheRowAndTellsTheSender(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	w.port.setRun(to, runStart, true)
	w.port.outcomes = []handlers.DeliverResult{{Outcome: handlers.DeliverUnknown}}
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hello")

	w.del.Tick(t.Context())
	assert.Equal(t, row{state: "failed", reason: sessionmsg.ReasonDeliveryUnknown}, w.row(t, id))
	want := fmt.Sprintf("[Message to #%d not delivered: delivery_unknown: the session did not confirm it; it may have arrived]", to)
	requireTold(t, w, from, want)
	assert.Equal(t, want, sessionmsg.UnconfirmedLine(to))

	ctx, cancel := context.WithCancel(t.Context())
	w.port.onRuns = cancel
	require.NoError(t, w.deliverer().Start(ctx))
	assert.Len(t, w.port.deliveries(), 1, "one Deliver call, not repeated by a new daemon")
	assert.Equal(t, "failed", w.row(t, id).state)
	assert.Len(t, w.toSession(t, from), 1, "told once")
}

// P26: the parent of a sub-session whose finish or start-failure line may
// be lost gets exactly one notice; a notice that may be lost is only logged,
// and a run that ended after the paste is handled as before (no notice).
func TestParentIsToldOnce(t *testing.T) {
	kinds := []struct {
		name, kind string
	}{{"finish", sessionmsg.KindFinished}, {"start failure", sessionmsg.KindFailure}}
	cases := []struct {
		name string
		run  func(t *testing.T, w *world, id int64)
	}{
		{"unknown", func(t *testing.T, w *world, _ int64) {
			w.port.outcomes = []handlers.DeliverResult{{Outcome: handlers.DeliverUnknown}}
			w.del.Tick(t.Context())
		}},
		{"error after the request", func(t *testing.T, w *world, _ int64) {
			w.port.answer = func(handlers.DeliverRequest) (handlers.DeliverResult, error, bool) {
				return handlers.DeliverResult{}, errors.New("reading the host's answer: EOF"), true
			}
			w.del.Tick(t.Context())
		}},
		{"restart", func(t *testing.T, w *world, id int64) {
			claimed, err := w.d.ClaimSessionMessage(t.Context(), id)
			require.NoError(t, err)
			require.True(t, claimed)
			ctx, cancel := context.WithCancel(t.Context())
			w.port.onRuns = cancel
			require.NoError(t, w.deliverer().Start(ctx))
		}},
	}
	for _, k := range kinds {
		for _, c := range cases {
			t.Run(k.name+"/"+c.name, func(t *testing.T) {
				w := newWorld(t)
				parent := w.session(t, "Lead", "waiting", 0)
				child := w.session(t, "API", "waiting", parent)
				w.port.setRun(parent, runStart, true)
				id := w.queue(t, k.kind, child, parent, "line about the child")

				c.run(t, w, id)

				assert.Equal(t, "failed", w.row(t, id).state)
				notices := w.toSession(t, parent)
				require.Len(t, notices, 1)
				assert.Equal(t, sessionmsg.KindFailure, notices[0].Kind)
				assert.True(t, notices[0].Notice)
				assert.Equal(t, fmt.Sprintf("[A line about sub-session #%d may not have reached you: read its state with list_sessions, include_stopped: true]", child),
					notices[0].Text)
				assert.Empty(t, w.toSession(t, child), "the child is not told")
			})
		}
	}

	t.Run("notice unknown", func(t *testing.T) {
		w := newWorld(t)
		parent := w.session(t, "Lead", "waiting", 0)
		child := w.session(t, "API", "waiting", parent)
		w.port.setRun(parent, runStart, true)
		id := w.notice(t, child, parent, sessionmsg.ParentNoticeLine(child))
		w.port.outcomes = []handlers.DeliverResult{{Outcome: handlers.DeliverUnknown}}

		w.del.Tick(t.Context())
		assert.Equal(t, "failed", w.row(t, id).state)
		assert.Empty(t, w.toSession(t, parent), "no chain of notices")
		assert.Empty(t, w.toSession(t, child))
		w.logMu.Lock()
		defer w.logMu.Unlock()
		assert.NotEmpty(t, w.logs)
	})

	t.Run("lost after paste", func(t *testing.T) {
		w := newWorld(t)
		parent := w.session(t, "Lead", "waiting", 0)
		child := w.session(t, "API", "waiting", parent)
		w.port.setRun(parent, runStart, true)
		id := w.queue(t, sessionmsg.KindFinished, child, parent, "done")
		w.port.outcomes = []handlers.DeliverResult{{Outcome: handlers.DeliverNoSession, Reason: sessionhost.LostAfterPaste}}

		w.del.Tick(t.Context())
		assert.Equal(t, row{state: "failed", reason: sessionmsg.ReasonDeliveryUnknown}, w.row(t, id))
		assert.Empty(t, w.toSession(t, parent))
	})
}

// P28: a request that never left the daemon puts the row back; it is sent
// once the host answers, nobody is told, the error is logged once. An
// error after the request went out stays final.
func TestNotSentRowGoesBack(t *testing.T) {
	for _, kind := range []string{sessionmsg.KindMessage, sessionmsg.KindFinished} {
		t.Run(kind, func(t *testing.T) {
			w := newWorld(t)
			from := w.session(t, "A", "waiting", 0)
			to := w.session(t, "B", "waiting", 0)
			if kind == sessionmsg.KindFinished {
				from = w.session(t, "Child", "waiting", to)
			}
			w.port.setRun(to, runStart, true)
			id := w.queue(t, kind, from, to, "hello")
			fails := 2
			sent := 0
			w.port.answer = func(handlers.DeliverRequest) (handlers.DeliverResult, error, bool) {
				if fails > 0 {
					fails--
					return handlers.DeliverResult{}, fmt.Errorf("dial: %w", askanswer.ErrDeliverNotSent), true
				}
				sent++
				return handlers.DeliverResult{Outcome: handlers.DeliverSubmitted}, nil, true
			}

			w.del.Tick(t.Context())
			assert.Equal(t, "queued", w.row(t, id).state)
			w.del.Tick(t.Context())
			assert.Equal(t, "queued", w.row(t, id).state)
			w.del.Tick(t.Context())
			assert.Equal(t, "delivered", w.row(t, id).state)
			assert.Equal(t, 1, sent)
			assert.Empty(t, w.toSession(t, from), "nobody is told")
			w.logMu.Lock()
			var notSent int
			for _, l := range w.logs {
				if strings.Contains(l, askanswer.ErrDeliverNotSent.Error()) {
					notSent++
				}
			}
			w.logMu.Unlock()
			assert.Equal(t, 1, notSent, "logged once until the error changes")
		})
	}

	t.Run("error after the request", func(t *testing.T) {
		w := newWorld(t)
		from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
		w.port.setRun(to, runStart, true)
		id := w.queue(t, sessionmsg.KindMessage, from, to, "hello")
		w.port.answer = func(handlers.DeliverRequest) (handlers.DeliverResult, error, bool) {
			return handlers.DeliverResult{}, errors.New("reading the host's answer: EOF"), true
		}
		w.del.Tick(t.Context())
		w.del.Tick(t.Context())
		assert.Equal(t, row{state: "failed", reason: sessionmsg.ReasonDeliveryUnknown}, w.row(t, id))
		assert.Len(t, w.port.deliveries(), 1, "never sent again")
		// A native-capable line: unconfirmed, not "stopped while typed".
		requireTold(t, w, from, sessionmsg.UnconfirmedLine(to))
	})
}

// slowWorld has two running recipients, slow and quick, one row each; the
// slow one's Deliver waits for release.
func slowWorld(t *testing.T) (w *world, slow, quick int64, entered, quickDone, release chan struct{}) {
	w = newWorld(t)
	from := w.session(t, "A", "waiting", 0)
	slow, quick = w.session(t, "Slow", "waiting", 0), w.session(t, "Quick", "waiting", 0)
	w.port.setRun(slow, runStart, true)
	w.port.setRun(quick, runStart, true)
	w.queue(t, sessionmsg.KindMessage, from, slow, "first")
	w.queue(t, sessionmsg.KindMessage, from, quick, "second")
	entered, quickDone, release = make(chan struct{}), make(chan struct{}), make(chan struct{})
	w.port.answer = func(r handlers.DeliverRequest) (handlers.DeliverResult, error, bool) {
		if r.SessionID == slow {
			close(entered)
			<-release
		} else {
			close(quickDone)
		}
		return handlers.DeliverResult{Outcome: handlers.DeliverSubmitted}, nil, true
	}
	return w, slow, quick, entered, quickDone, release
}

// P23: a recipient slow to confirm a line never holds another's line up.
func TestSlowRecipientDoesNotHoldAnother(t *testing.T) {
	w, _, quick, entered, quickDone, release := slowWorld(t)
	done := make(chan struct{})
	go func() { defer close(done); w.del.Tick(t.Context()) }()
	<-entered
	<-quickDone // reached while the slow one is still inside its Deliver
	close(release)
	<-done
	assert.Equal(t, "delivered", w.row(t, w.toSessionRowID(t, quick)).state)
}

// The tick ends only after every group: upkeep never overlaps a delivery.
func TestTickEndsAfterItsGroups(t *testing.T) {
	w, _, _, entered, quickDone, release := slowWorld(t)
	done := make(chan struct{})
	go func() { defer close(done); w.del.Tick(t.Context()) }()
	<-entered
	<-quickDone
	select {
	case <-done:
		t.Fatal("the tick ended while a group was still delivering")
	default:
	}
	close(release)
	<-done
	assert.Len(t, w.port.deliveries(), 2)
}

// Inside one recipient the rows go in queue order.
func TestOrderInsideOneRecipient(t *testing.T) {
	w := newWorld(t)
	from := w.session(t, "A", "waiting", 0)
	to, other := w.session(t, "B", "waiting", 0), w.session(t, "C", "waiting", 0)
	w.port.setRun(to, runStart, true)
	w.port.setRun(other, runStart, true)
	// Typed is final and stamps no submit, so every row goes in one tick.
	w.port.answer = func(handlers.DeliverRequest) (handlers.DeliverResult, error, bool) {
		return handlers.DeliverResult{Outcome: handlers.DeliverTyped}, nil, true
	}
	for i := range 5 {
		w.queue(t, sessionmsg.KindMessage, from, to, fmt.Sprintf("to B %d", i))
		w.queue(t, sessionmsg.KindMessage, from, other, fmt.Sprintf("to C %d", i))
	}
	w.del.Tick(t.Context())
	var toB []string
	for _, d := range w.port.deliveries() {
		if d.SessionID == to {
			toB = append(toB, d.Text)
		}
	}
	require.Len(t, toB, 5)
	for i, text := range toB {
		assert.Contains(t, text, fmt.Sprintf("to B %d", i))
	}
}

// A tick's wakes run one at a time, also when one comes from a running
// recipient's group (its run ended after the tick's list): each reaches the
// session's lock holding wakeMu, so no other wake can be past its own
// wakeMu.Lock meanwhile. TryLock tells it without a race window to open.
func TestWakesStayOneAtATime(t *testing.T) {
	w := newWorld(t)
	from := w.session(t, "A", "waiting", 0)
	ended, stopped := w.session(t, "Ended", "waiting", 0), w.session(t, "Stopped", "waiting", 0)
	w.port.setRun(ended, runStart, true)
	w.port.onLive = func(id int64) {
		if id == ended {
			w.port.setRun(ended, time.Time{}, false)
		}
	}
	var reached, unguarded atomic.Int32
	w.port.atLock = func() {
		reached.Add(1)
		if w.del.wakeMu.TryLock() {
			w.del.wakeMu.Unlock()
			unguarded.Add(1)
		}
	}
	w.queue(t, sessionmsg.KindMessage, from, ended, "one")
	w.queue(t, sessionmsg.KindMessage, from, stopped, "two")

	w.del.Tick(t.Context())
	assert.ElementsMatch(t, []int64{ended, stopped}, w.port.resumes())
	assert.Equal(t, int32(2), reached.Load(), "both wakes reach the session's lock")
	assert.Zero(t, unguarded.Load(), "a wake reached the session's lock without wakeMu")
}

// A native hold (busy or slow channel) puts the row back like any hold.
func TestHeldNativeReasonsRequeue(t *testing.T) {
	for _, reason := range []string{sessionhost.HeldNativeBusy, sessionhost.HeldNativeSlow} {
		t.Run(reason, func(t *testing.T) {
			w := newWorld(t)
			from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
			w.port.setRun(to, runStart, true)
			w.port.outcomes = []handlers.DeliverResult{{Outcome: handlers.DeliverHeld, Reason: reason}}
			id := w.queue(t, sessionmsg.KindMessage, from, to, "hello")

			w.del.Tick(t.Context())
			assert.Equal(t, "queued", w.row(t, id).state)
			assert.Empty(t, w.toSession(t, from))
			w.del.Tick(t.Context())
			assert.Equal(t, "delivered", w.row(t, id).state)
			assert.Len(t, w.port.deliveries(), 2)
		})
	}
}

// After a native submit the next line waits for the prompt hook, or for
// BusyAfterSubmit without one.
func TestNextLineGoesAfterThePromptHook(t *testing.T) {
	for _, hook := range []bool{true, false} {
		t.Run(fmt.Sprintf("hook=%v", hook), func(t *testing.T) {
			w := newWorld(t)
			from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
			w.port.setRun(to, runStart, true)
			first := w.queue(t, sessionmsg.KindMessage, from, to, "one")
			second := w.queue(t, sessionmsg.KindMessage, from, to, "two")

			w.del.Tick(t.Context())
			require.Len(t, w.port.deliveries(), 1)
			assert.True(t, w.port.deliveries()[0].AllowNative)
			assert.Equal(t, "delivered", w.row(t, first).state)
			assert.Equal(t, "queued", w.row(t, second).state)

			w.now = w.now.Add(2 * time.Second)
			w.del.Tick(t.Context())
			assert.Len(t, w.port.deliveries(), 1, "the agent has not taken the line yet")

			if hook {
				w.setState(t, to, "waiting", w.now.Add(-time.Second), false)
			} else {
				w.now = w.now.Add(sessionline.BusyAfterSubmit)
			}
			w.del.Tick(t.Context())
			assert.Len(t, w.port.deliveries(), 2)
			assert.Equal(t, "delivered", w.row(t, second).state)
		})
	}
}

// toSessionRowID is the id of the only row ever queued to session id.
func (w *world) toSessionRowID(t *testing.T, id int64) int64 {
	t.Helper()
	var rowID int64
	require.NoError(t, w.d.QueryRow(`SELECT id FROM session_messages WHERE to_session_id = ?`, id).Scan(&rowID))
	return rowID
}

// A tick's wakes go in queue order even when a recipient's first row is one
// that never wakes (a notice): grouping the stopped rows by recipient would
// wake that recipient, through its later row, ahead of one queued before it.
func TestWakesKeepQueueOrder(t *testing.T) {
	w := newWorld(t)
	from := w.session(t, "A", "waiting", 0)
	first, second := w.session(t, "First", "waiting", 0), w.session(t, "Second", "waiting", 0)
	_, err := w.d.InsertSessionMessage(t.Context(), db.SessionMessage{WorkbenchID: w.wb,
		FromSessionID: nullID(from), ToSessionID: nullID(second), Kind: sessionmsg.KindFailure,
		Text: "notice", Notice: true, CreatedAt: sentAt.Format(time.RFC3339)})
	require.NoError(t, err)
	w.queue(t, sessionmsg.KindMessage, from, first, "one")
	w.queue(t, sessionmsg.KindMessage, from, second, "two")

	w.del.Tick(t.Context())
	assert.Equal(t, []int64{first, second}, w.port.resumes())
}

// A child deleted while its finish line was out: the row still fails, and
// the parent gets no notice sending it to look up a child it cannot list.
func TestParentNotToldAboutADeletedChild(t *testing.T) {
	w := newWorld(t)
	parent := w.session(t, "Lead", "waiting", 0)
	child := w.session(t, "API", "waiting", parent)
	w.port.setRun(parent, runStart, true)
	id := w.queue(t, sessionmsg.KindFinished, child, parent, "done")
	w.port.answer = func(handlers.DeliverRequest) (handlers.DeliverResult, error, bool) {
		_, err := w.d.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, child)
		require.NoError(t, err)
		return handlers.DeliverResult{Outcome: handlers.DeliverUnknown}, nil, true
	}

	w.del.Tick(t.Context())
	assert.Equal(t, "failed", w.row(t, id).state)
	assert.Empty(t, w.toSession(t, parent))
}

// A line too large for one host frame is refused before any byte went out,
// and no retry can send it: the row fails once, its sender is told, and it
// is never requeued (#3436).
func TestTooLargeLineFailsOnce(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	w.port.setRun(to, runStart, true)
	w.port.answer = func(handlers.DeliverRequest) (handlers.DeliverResult, error, bool) {
		return handlers.DeliverResult{}, fmt.Errorf("delivering into session %d: deliver: %w", to, sessionhost.ErrDeliverTooLarge), true
	}
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")

	w.del.Tick(t.Context())
	w.del.Tick(t.Context())
	assert.Len(t, w.port.deliveries(), 1)
	r := w.row(t, id)
	assert.Equal(t, "failed", r.state)
	assert.Equal(t, sessionmsg.ReasonTooLarge, r.reason)
	requireTold(t, w, from, sessionmsg.FailureLine(to, sessionmsg.ReasonTooLarge))
}

// A reply too large to read came after the request went out: the line may
// have landed, so it is no too_large refusal. The row fails unconfirmed,
// the sender is told so, and it is never requeued (#3436).
func TestOversizedReplyIsUnconfirmed(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	w.port.setRun(to, runStart, true)
	w.port.answer = func(handlers.DeliverRequest) (handlers.DeliverResult, error, bool) {
		return handlers.DeliverResult{}, fmt.Errorf("delivering into session %d: deliver: %w", to, sessionhost.ErrFrameTooLarge), true
	}
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")

	w.del.Tick(t.Context())
	w.del.Tick(t.Context())
	assert.Len(t, w.port.deliveries(), 1, "never requeued")
	assert.Equal(t, row{state: "failed", reason: sessionmsg.ReasonDeliveryUnknown}, w.row(t, id))
	requireTold(t, w, from, sessionmsg.UnconfirmedLine(to))
}

// A too_large row whose receiver was deleted while the request was refused
// still fails, with its sender's line in the same write: no error, nothing
// left delivering (#3436).
func TestTooLargeWithReceiverDeleted(t *testing.T) {
	w := newWorld(t)
	from, to := w.session(t, "A", "waiting", 0), w.session(t, "B", "waiting", 0)
	w.port.setRun(to, runStart, true)
	w.port.answer = func(handlers.DeliverRequest) (handlers.DeliverResult, error, bool) {
		_, err := w.d.Exec(`DELETE FROM terminal_sessions WHERE id = ?`, to)
		require.NoError(t, err)
		return handlers.DeliverResult{}, fmt.Errorf("delivering into session %d: deliver: %w", to, sessionhost.ErrDeliverTooLarge), true
	}
	id := w.queue(t, sessionmsg.KindMessage, from, to, "hi")

	w.del.Tick(t.Context())
	assert.Equal(t, row{state: "failed", reason: sessionmsg.ReasonTooLarge}, w.row(t, id))
	var delivering int
	require.NoError(t, w.d.QueryRow(`SELECT COUNT(*) FROM session_messages WHERE state = 'delivering'`).Scan(&delivering))
	assert.Zero(t, delivering)
	told := w.toSession(t, from)
	require.Len(t, told, 1)
	assert.Equal(t, sessionmsg.FailureLine(to, sessionmsg.ReasonTooLarge), told[0].Text)
	assert.False(t, told[0].FromSessionID.Valid, "the deleted receiver's end is blank")
	w.logMu.Lock()
	defer w.logMu.Unlock()
	for _, l := range w.logs {
		assert.NotContains(t, l, "FOREIGN KEY")
		assert.NotContains(t, l, "telling session")
	}
}
