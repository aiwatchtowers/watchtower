package watchmanact

import (
	"testing"
	"time"

	"watchtower/internal/watchmangoal"
)

// The first check-in of a goal waits five minutes for the session's answer,
// and runs at once when the session read the hand-over and stopped (spec
// 2026-12-29-watchman-manager-design §3.2).
func TestStop_PullsTheFirstCheckin(t *testing.T) {
	stamp := func(at time.Time) string { return at.UTC().Format(time.RFC3339) }
	stopped := stallT0.Add(time.Minute) // the hand-over is at stallT0
	tick := stopped.Add(5 * time.Second)
	due := stamp(stallT0.Add(5 * time.Minute))
	for name, c := range map[string]struct {
		stop      time.Time
		startDone string
		slot      string
		unread    bool
		want      string
	}{
		"a minute after the hand-over": {stop: stopped, want: stamp(tick)},
		"after the start turn":         {stop: stopped, startDone: stamp(stallT0), want: due},
		"the slot is being run":        {stop: stopped, slot: stamp(stallT0), want: due},
		"idle since before it":         {stop: stallT0.Add(-time.Minute), want: due},
		"it has not read the line":     {stop: stopped, unread: true, want: due},
	} {
		t.Run(name, func(t *testing.T) {
			e := newStallEnv(t)
			_, err := e.db.Exec(`UPDATE watchman_arming SET armed_at = ?`, stamp(stallT0))
			e.must(err)
			_, err = e.db.Exec(`INSERT INTO watchman_goals (target_id, goal, updated_at, updated_by, start_done_at, checkin_slot, checkin_due_at)
				VALUES (?, 'Ship the export', ?, 'owner_ui', ?, NULLIF(?, ''), ?)`, e.target, stamp(stallT0), c.startDone, c.slot, due)
			e.must(err)
			state, delivered := "delivered", any(stamp(stallT0.Add(time.Second)))
			if c.unread {
				state, delivered = "queued", nil
			}
			_, err = e.db.Exec(`INSERT INTO session_messages (workbench_id, to_session_id, kind, text, state, created_at, delivered_at, goal_target_id)
				VALUES (?, ?, 'message', ?, ?, ?, ?, ?)`, e.wb, e.session, watchmangoal.HandoverMessage(e.target), state, stamp(stallT0), delivered, e.target)
			e.must(err)

			e.stop(c.stop)
			e.check(tick)

			var got string
			e.must(e.db.QueryRow(`SELECT checkin_due_at FROM watchman_goals WHERE target_id = ?`, e.target).Scan(&got))
			if got != c.want {
				t.Fatalf("checkin_due_at = %s, want %s", got, c.want)
			}
		})
	}
}
